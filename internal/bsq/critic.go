package bsq

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/spec"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

const (
	ContractSchemaVersion = "1.0"
	VerdictSchemaVersion  = "1.0"
)

// CriticVerdictStatus represents the final pass/fail outcome of a critic pass.
type CriticVerdictStatus string

const (
	VerdictPass CriticVerdictStatus = "PASS"
	VerdictFail CriticVerdictStatus = "FAIL"
)

// FindingSeverity classifies whether a Critic finding blocks merge or is advisory-only.
type FindingSeverity string

const (
	SeverityBlocking FindingSeverity = "BLOCKING"
	SeverityAdvisory FindingSeverity = "ADVISORY"
)

const (
	RevertOutcomePass                    = "pass"
	RevertOutcomeFail                    = "fail"
	RevertOutcomeInconclusiveAPIAddition = "inconclusive_api_addition"
	RevertOutcomeSkipped                 = "skipped"

	FindingOwnershipViolation = "OWNERSHIP_VIOLATION"
	FindingCheckFailed        = "CHECK_FAILED"
	FindingLinterFailed       = "LINTER_FAILED"
	FindingTautologyTest      = "TAUTOLOGY_TEST"
	FindingRevertCheckFailed  = "REVERT_CHECK_FAILED"
	FindingAssertionUnmet     = "ASSERTION_UNMET"
	FindingStaleVerdict       = "STALE_VERDICT"
)

var (
	taskIDRe  = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	diffSHARe = regexp.MustCompile(`^[a-f0-9]{40,64}$`)
)

type BehavioralAssertion struct {
	ID               string `json:"id"`
	Description      string `json:"description"`
	VerificationHint string `json:"verification_hint"`
}

type AcceptanceContract struct {
	SchemaVersion        string                `json:"schema_version"`
	TaskID               string                `json:"task_id"`
	RunID                string                `json:"run_id,omitempty"`
	BaseRef              string                `json:"base_ref,omitempty"`
	Goal                 string                `json:"goal"`
	OwnedPaths           []string              `json:"owned_paths"`
	ForbiddenPaths       []string              `json:"forbidden_paths"`
	RequiredChecks       []string              `json:"required_checks"`
	BehavioralAssertions []BehavioralAssertion `json:"behavioral_assertions"`
	CreatedAt            time.Time             `json:"created_at,omitempty"`
	CreatedBy            string                `json:"created_by,omitempty"`
}

type EvidenceCommand struct {
	Command    string `json:"command"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Summary    string `json:"summary"`
}

type BlockingFinding struct {
	Code        string          `json:"code"`
	Severity    FindingSeverity `json:"severity,omitempty"`
	File        string          `json:"file"`
	Line        int             `json:"line"`
	Message     string          `json:"message"`
	Remediation string          `json:"remediation"`
}

type AdvisoryFinding = BlockingFinding

type AntiFalsificationSummary struct {
	StaticViolations    int    `json:"static_violations"`
	OwnershipViolations int    `json:"ownership_violations"`
	RevertCheckRan      bool   `json:"revert_check_ran"`
	RevertCheckPassed   bool   `json:"revert_check_passed"`
	RevertCheckOutcome  string `json:"revert_check_outcome"`
}

type CriticVerdict struct {
	SchemaVersion     string                    `json:"schema_version"`
	TaskID            string                    `json:"task_id"`
	Verdict           CriticVerdictStatus       `json:"verdict"`
	Attempt           int                       `json:"attempt"`
	DiffSHA           string                    `json:"diff_sha"`
	BaseSHA           string                    `json:"base_sha,omitempty"`
	HeadSHA           string                    `json:"head_sha,omitempty"`
	CriticModel       string                    `json:"critic_model"`
	DurationMs        int64                     `json:"duration_ms"`
	EvidenceCommands  []EvidenceCommand         `json:"evidence_commands"`
	BlockingFindings  []BlockingFinding         `json:"blocking_findings"`
	AdvisoryFindings  []AdvisoryFinding         `json:"advisory_findings,omitempty"`
	AntiFalsification *AntiFalsificationSummary `json:"anti_falsification,omitempty"`
	CreatedAt         time.Time                 `json:"created_at,omitempty"`
}

func checkNonEmpty(prefix string, fields ...[2]string) error {
	for _, f := range fields {
		if strings.TrimSpace(f[1]) == "" {
			return fmt.Errorf("%s %s must not be empty", prefix, f[0])
		}
	}
	return nil
}

func requireNonEmptySlice(items []string, field string) error {
	if len(items) == 0 {
		return fmt.Errorf("acceptance contract %s must not be empty", field)
	}
	for i, s := range items {
		if strings.TrimSpace(s) == "" {
			return fmt.Errorf("acceptance contract %s[%d] must not be empty", field, i)
		}
	}
	return nil
}

// ValidateAcceptanceContract validates c against RFC-001 Section 3.3.
func ValidateAcceptanceContract(c AcceptanceContract) error {
	if c.SchemaVersion != ContractSchemaVersion {
		return fmt.Errorf("acceptance contract schema_version %q != %q", c.SchemaVersion, ContractSchemaVersion)
	}
	if !taskIDRe.MatchString(c.TaskID) {
		return fmt.Errorf("acceptance contract task_id %q must match ^[a-zA-Z0-9._-]+$", c.TaskID)
	}
	if err := checkNonEmpty("acceptance contract", [2]string{"goal", c.Goal}); err != nil {
		return err
	}
	if err := requireNonEmptySlice(c.OwnedPaths, "owned_paths"); err != nil {
		return err
	}
	if err := requireNonEmptySlice(c.RequiredChecks, "required_checks"); err != nil {
		return err
	}
	if len(c.BehavioralAssertions) == 0 {
		return errors.New("acceptance contract behavioral_assertions must contain at least one item")
	}
	for i, a := range c.BehavioralAssertions {
		if err := checkNonEmpty(fmt.Sprintf("acceptance contract behavioral_assertions[%d]", i),
			[2]string{"id", a.ID}, [2]string{"description", a.Description}, [2]string{"verification_hint", a.VerificationHint}); err != nil {
			return err
		}
	}
	return nil
}

// ValidateCriticVerdict validates v against RFC-001 Section 3.3.
func ValidateCriticVerdict(v CriticVerdict) error {
	if v.SchemaVersion != VerdictSchemaVersion {
		return fmt.Errorf("critic verdict schema_version %q != %q", v.SchemaVersion, VerdictSchemaVersion)
	}
	if err := checkNonEmpty("critic verdict", [2]string{"task_id", v.TaskID}); err != nil {
		return err
	}
	if v.Verdict != VerdictPass && v.Verdict != VerdictFail {
		return fmt.Errorf("critic verdict status %q must be PASS or FAIL", v.Verdict)
	}
	if v.Attempt < 1 {
		return fmt.Errorf("critic verdict attempt %d must be >= 1", v.Attempt)
	}
	if !diffSHARe.MatchString(v.DiffSHA) {
		return fmt.Errorf("critic verdict diff_sha %q must match ^[a-f0-9]{40,64}$", v.DiffSHA)
	}
	if v.DurationMs < 0 {
		return fmt.Errorf("critic verdict duration_ms %d must be >= 0", v.DurationMs)
	}
	for i, ev := range v.EvidenceCommands {
		if err := checkNonEmpty(fmt.Sprintf("critic verdict evidence_commands[%d]", i), [2]string{"command", ev.Command}, [2]string{"summary", ev.Summary}); err != nil {
			return err
		}
	}
	for i, bf := range v.BlockingFindings {
		if err := validateFinding("blocking_findings", i, bf); err != nil {
			return err
		}
	}
	for i, af := range v.AdvisoryFindings {
		if err := validateFinding("advisory_findings", i, af); err != nil {
			return err
		}
	}
	if af := v.AntiFalsification; af != nil {
		if af.StaticViolations < 0 || af.OwnershipViolations < 0 {
			return errors.New("critic verdict anti_falsification violation counts must be >= 0")
		}
		switch af.RevertCheckOutcome {
		case RevertOutcomePass, RevertOutcomeFail, RevertOutcomeInconclusiveAPIAddition, RevertOutcomeSkipped:
		default:
			return fmt.Errorf("critic verdict anti_falsification.revert_check_outcome %q is invalid", af.RevertCheckOutcome)
		}
	}
	return nil
}

func validateFinding(field string, idx int, f BlockingFinding) error {
	if err := checkNonEmpty(fmt.Sprintf("critic verdict %s[%d]", field, idx), [2]string{"code", f.Code}, [2]string{"message", f.Message}, [2]string{"remediation", f.Remediation}); err != nil {
		return err
	}
	if f.Severity != "" && f.Severity != SeverityBlocking && f.Severity != SeverityAdvisory {
		return fmt.Errorf("critic verdict %s[%d].severity %q must be BLOCKING or ADVISORY", field, idx, f.Severity)
	}
	if f.Line < 0 {
		return fmt.Errorf("critic verdict %s[%d].line must be >= 0", field, idx)
	}
	return nil
}

// CriticVerdictJSONSchema returns the Draft 2020-12 JSON schema for CriticVerdict.
func CriticVerdictJSONSchema() string {
	const findingSchema = `{"type":"array","items":{"type":"object","additionalProperties":false,"required":["code","file","line","message","remediation"],"properties":{"code":{"type":"string"},"severity":{"type":"string","enum":["BLOCKING","ADVISORY"]},"file":{"type":"string"},"line":{"type":"integer","minimum":0},"message":{"type":"string"},"remediation":{"type":"string"}}}}`
	return fmt.Sprintf(`{"$schema":"https://json-schema.org/draft/2020-12/schema","title":"FlightDeckCriticVerdict","type":"object","additionalProperties":false,"required":["schema_version","task_id","verdict","attempt","evidence_commands","blocking_findings","diff_sha","critic_model","duration_ms"],"properties":{"schema_version":{"type":"string","const":"1.0"},"task_id":{"type":"string"},"verdict":{"type":"string","enum":["PASS","FAIL"]},"attempt":{"type":"integer","minimum":1},"diff_sha":{"type":"string","pattern":"^[a-f0-9]{40,64}$"},"base_sha":{"type":"string"},"head_sha":{"type":"string"},"critic_model":{"type":"string"},"duration_ms":{"type":"integer","minimum":0},"evidence_commands":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["command","exit_code","summary"],"properties":{"command":{"type":"string"},"exit_code":{"type":"integer"},"duration_ms":{"type":"integer"},"summary":{"type":"string"}}}},"blocking_findings":%s,"advisory_findings":%s,"anti_falsification":{"type":"object","additionalProperties":false,"properties":{"static_violations":{"type":"integer","minimum":0},"ownership_violations":{"type":"integer","minimum":0},"revert_check_ran":{"type":"boolean"},"revert_check_passed":{"type":"boolean"},"revert_check_outcome":{"type":"string","enum":["pass","fail","inconclusive_api_addition","skipped"]}}},"created_at":{"type":"string","format":"date-time"}}}`, findingSchema, findingSchema)
}

// ContractPath returns `.bsq/contracts/<task-id>.json` under workdir.
func ContractPath(workdir, taskID string) string {
	return ResolveRepoStatePath(workdir, "contracts", taskID+".json")
}

// VerdictPath returns `.bsq/verdicts/<task-id>-attempt-<N>.json` under workdir.
func VerdictPath(workdir, taskID string, attempt int) string {
	return ResolveRepoStatePath(workdir, "verdicts", fmt.Sprintf("%s-attempt-%d.json", taskID, attempt))
}

func loadJSONValidated[T any](path, label string, validate func(T) error) (T, error) {
	var zero, v T
	data, err := os.ReadFile(path)
	if err != nil {
		return zero, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return zero, fmt.Errorf("parse %s: %w", label, err)
	}
	return v, validate(v)
}

// WriteAcceptanceContract validates and atomically writes c to ContractPath(workdir, c.TaskID).
func WriteAcceptanceContract(workdir string, c AcceptanceContract) error {
	if err := ValidateAcceptanceContract(c); err != nil {
		return err
	}
	if c.ForbiddenPaths == nil {
		c.ForbiddenPaths = []string{}
	}
	_ = EnsureGitInfoExclude(workdir, ".bsq/")
	return WriteJSONAtomic(ContractPath(workdir, c.TaskID), c, 0o644)
}

// LoadAcceptanceContract reads and validates the AcceptanceContract for taskID.
func LoadAcceptanceContract(workdir, taskID string) (AcceptanceContract, error) {
	if !taskIDRe.MatchString(taskID) {
		return AcceptanceContract{}, fmt.Errorf("invalid task_id %q", taskID)
	}
	return loadJSONValidated(ContractPath(workdir, taskID), "acceptance contract", ValidateAcceptanceContract)
}

// WriteCriticVerdict validates and atomically writes v to VerdictPath(workdir, v.TaskID, v.Attempt).
func WriteCriticVerdict(workdir string, v CriticVerdict) error {
	if err := ValidateCriticVerdict(v); err != nil {
		return err
	}
	if v.EvidenceCommands == nil {
		v.EvidenceCommands = []EvidenceCommand{}
	}
	if v.BlockingFindings == nil {
		v.BlockingFindings = []BlockingFinding{}
	}
	_ = EnsureGitInfoExclude(workdir, ".bsq/")
	return WriteJSONAtomic(VerdictPath(workdir, v.TaskID, v.Attempt), v, 0o644)
}

// LoadCriticVerdict reads and validates a single CriticVerdict attempt receipt.
func LoadCriticVerdict(workdir, taskID string, attempt int) (CriticVerdict, error) {
	if !taskIDRe.MatchString(taskID) {
		return CriticVerdict{}, fmt.Errorf("invalid task_id %q", taskID)
	}
	if attempt < 1 {
		return CriticVerdict{}, fmt.Errorf("invalid attempt %d", attempt)
	}
	return loadJSONValidated(VerdictPath(workdir, taskID, attempt), "critic verdict", ValidateCriticVerdict)
}

// ListCriticVerdicts returns all valid persisted verdicts for taskID sorted by attempt ascending.
func ListCriticVerdicts(workdir, taskID string) ([]CriticVerdict, error) {
	if !taskIDRe.MatchString(taskID) {
		return nil, fmt.Errorf("invalid task_id %q", taskID)
	}
	entries, err := os.ReadDir(ResolveRepoStatePath(workdir, "verdicts"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	prefix, suffix := taskID+"-attempt-", ".json"
	var verdicts []CriticVerdict
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		if attempt, convErr := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)); convErr == nil && attempt >= 1 {
			v, loadErr := LoadCriticVerdict(workdir, taskID, attempt)
			if loadErr != nil {
				return nil, loadErr
			}
			verdicts = append(verdicts, v)
		}
	}
	sort.Slice(verdicts, func(i, j int) bool { return verdicts[i].Attempt < verdicts[j].Attempt })
	return verdicts, nil
}

// LoadLatestCriticVerdict returns the highest-attempt CriticVerdict for taskID.
func LoadLatestCriticVerdict(workdir, taskID string) (CriticVerdict, error) {
	verdicts, err := ListCriticVerdicts(workdir, taskID)
	if err != nil {
		return CriticVerdict{}, err
	}
	if len(verdicts) == 0 {
		return CriticVerdict{}, fmt.Errorf("no critic verdicts for task %q: %w", taskID, os.ErrNotExist)
	}
	return verdicts[len(verdicts)-1], nil
}

// CriticConfig holds resolved settings for the zero-context adversarial critic.
type CriticConfig struct {
	Enabled, RevertCheck           *bool
	MaxAttempts                    int64
	Backend, Model, Effort, Rubric string
	Timeout                        time.Duration
}

func (c CriticConfig) IsEnabled() bool {
	return c.Enabled == nil && DefaultCriticEnabled || (c.Enabled != nil && *c.Enabled)
}
func (c CriticConfig) IsRevertCheck() bool {
	return c.RevertCheck == nil && DefaultCriticRevertCheck || (c.RevertCheck != nil && *c.RevertCheck)
}

// ResolveCriticConfig resolves all critic configuration settings.
func ResolveCriticConfig(workdir string, explicit CriticConfig, getenv func(string) string) CriticConfig {
	enabled := ResolveBoolConfig(explicit.Enabled, workdir, EnvCriticEnabled, DefaultCriticEnabled, getenv)
	revertCheck := ResolveBoolConfig(explicit.RevertCheck, workdir, EnvCriticRevertCheck, DefaultCriticRevertCheck, getenv)
	var explicitTimeout *time.Duration
	if explicit.Timeout > 0 {
		t := explicit.Timeout
		explicitTimeout = &t
	}
	return CriticConfig{
		Enabled: &enabled, RevertCheck: &revertCheck,
		MaxAttempts: ResolveInt64Config(explicit.MaxAttempts, workdir, EnvCriticMaxAttempts, DefaultCriticMaxAttempts, getenv),
		Backend:     ResolveStringConfig(explicit.Backend, workdir, EnvCriticBackend, DefaultCriticBackend, getenv),
		Model:       ResolveStringConfig(explicit.Model, workdir, EnvCriticModel, DefaultCriticModel, getenv),
		Effort:      ResolveStringConfig(explicit.Effort, workdir, EnvCriticEffort, DefaultCriticEffort, getenv),
		Timeout:     ResolveDurationConfig(explicitTimeout, workdir, EnvCriticTimeout, DefaultCriticTimeout, false, getenv),
		Rubric:      ResolveStringConfig(explicit.Rubric, workdir, EnvCriticRubric, DefaultCriticRubric, getenv),
	}
}

const rubricTruncatedSuffix = "\n\n[truncated: custom critic rubric exceeded 16 KB limit]"

// LoadCriticRubric reads an optional per-repo custom critic rubric file, capped at 16 KB.
func LoadCriticRubric(workdir, rubricPath string) (string, error) {
	p := strings.TrimSpace(rubricPath)
	if p == "" || p == DefaultCriticRubric {
		p = ResolveRepoStatePath(workdir, "critic-rubric.md")
	} else if !filepath.IsAbs(p) {
		p = filepath.Join(workdir, p)
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("open critic rubric %s: %w", p, err)
	}
	defer func() { _ = f.Close() }()
	return policy.ReadBoundedRubricFile(f, p)
}

// BuildAgyCriticCommand builds the zero-context headless `agy -p` command.
func BuildAgyCriticCommand(ctx context.Context, workdir, schemaFile, prompt string, cfg CriticConfig) *exec.Cmd {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultCriticTimeout
	}
	args := []string{"-p", "--output-format", "json", "--json-schema", schemaFile}
	if m := strings.TrimSpace(cfg.Model); m != "" {
		args = append(args, "--model", m)
	}
	args = append(args, "--effort", firstNonEmpty(strings.TrimSpace(cfg.Effort), DefaultCriticEffort), "--mode", "plan", "--disable-slash-commands", "--new-project", "--sandbox", "--print-timeout", timeout.String(), prompt)
	cmd := exec.CommandContext(ctx, "agy", args...)
	cmd.Dir = workdir
	env := withEnvOverride(os.Environ(), "BSQ_ROLE", "critic")
	if strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" {
		isolatedHome := filepath.Join(StateRootDir(os.Getenv), "agy-critic-home")
		if _, err := WriteAgyGeminiSettings(isolatedHome); err == nil {
			env = withEnvOverride(env, "GEMINI_CLI_HOME", isolatedHome)
		}
	}
	cmd.Env = env
	return cmd
}

// BuildClaudeCriticCommand builds the Amendment 1.4 strict headless `claude -p` critic command.
func BuildClaudeCriticCommand(ctx context.Context, workdir, schemaJSON, prompt string, cfg CriticConfig) *exec.Cmd {
	if ctx == nil {
		ctx = context.Background()
	}
	args := []string{"-p", "--output-format", "json", "--no-session-persistence", "--permission-mode", "dontAsk", "--json-schema", schemaJSON}
	if m := strings.TrimSpace(cfg.Model); m != "" {
		args = append(args, "--model", m)
	}
	args = append(args, "--tools", "Read,Grep,Glob,Bash", "--disallowedTools", "Edit,Write,MultiEdit,NotebookEdit,Agent", "--max-turns", "12", prompt)
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = workdir
	cmd.Env = withEnvOverride(os.Environ(), "BSQ_ROLE", "critic")
	return cmd
}

func withEnvOverride(base []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+val)
}

// ComputeDiffSHA computes the lowercase hex SHA-256 of `git diff <baseRef>..<headRef>`.
func ComputeDiffSHA(ctx context.Context, workdir, baseRef, headRef string) (string, error) {
	sha, _, err := computeDiffAndSHA(ctx, workdir, baseRef, headRef)
	return sha, err
}

func computeDiffAndSHA(ctx context.Context, workdir, baseRef, headRef string) (string, string, error) {
	out, err := runGitOutput(ctx, workdir, "diff", fmt.Sprintf("%s..%s", baseRef, headRef))
	if err != nil {
		return "", "", fmt.Errorf("git diff %s..%s: %w", baseRef, headRef, err)
	}
	sum := sha256.Sum256([]byte(out))
	return hex.EncodeToString(sum[:]), out, nil
}

// VerifyVerdictFreshness recomputes diff_sha for <baseRef>..<headRef> and returns STALE_VERDICT on mismatch.
func VerifyVerdictFreshness(ctx context.Context, workdir string, verdict CriticVerdict, baseRef, headRef string) error {
	currentSHA, err := ComputeDiffSHA(ctx, workdir, baseRef, headRef)
	if err != nil {
		return err
	}
	if currentSHA != verdict.DiffSHA {
		return fmt.Errorf("%s: verdict diff_sha %s does not match current diff %s", FindingStaleVerdict, verdict.DiffSHA, currentSHA)
	}
	return nil
}

type CriticLLMRequest struct {
	Workdir, BaseSHA, HeadSHA, DiffSHA, DiffText, Prompt, SchemaJSON, SchemaPath string
	Config                                                                       CriticConfig
	Contract                                                                     AcceptanceContract
	Attempt                                                                      int
	AntiFalsification                                                            AntiFalsificationSummary
	EvidenceCommands                                                             []EvidenceCommand
}

type CriticRunOptions struct {
	Workdir, TaskID, BaseRef, HeadRef, Session, Pane, OrgPackDir, Acorn, SpecPath, StateDir string
	Attempt, PRNumber                                                                       int
	Contract                                                                                *AcceptanceContract
	Config                                                                                  CriticConfig
	SkipLinters                                                                             bool
	Getenv                                                                                  func(string) string
	Now                                                                                     func() time.Time
	CheckRunner                                                                             func(ctx context.Context, workdir, cmdStr string, env []string) (output []byte, exitCode int, err error)
	LinterLookPath                                                                          func(string) (string, error)
	LinterRunner                                                                            func(ctx context.Context, opts LinterRunOptions) (LinterSuiteResult, error)
	LLMRunner                                                                               func(ctx context.Context, req CriticLLMRequest) (CriticVerdict, error)
}

type CriticRunResult struct {
	Verdict                                              CriticVerdict
	VerdictPath, Prompt, DetachedWorkdir, EscalationCard string
	Escalated                                            bool
}

// RunCritic executes the P1.1 Zero-Context Adversarial Critic pass.
func RunCritic(ctx context.Context, opts CriticRunOptions) (CriticRunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	startTime := nowFn()
	if strings.TrimSpace(opts.Workdir) == "" {
		return CriticRunResult{}, errors.New("critic workdir must not be empty")
	}
	cfg := ResolveCriticConfig(opts.Workdir, opts.Config, opts.Getenv)
	if !cfg.IsEnabled() {
		return CriticRunResult{}, errors.New("critic is disabled by configuration")
	}
	var contract AcceptanceContract
	var err error
	if opts.Contract != nil {
		contract = *opts.Contract
		err = ValidateAcceptanceContract(contract)
	} else {
		contract, err = LoadAcceptanceContract(opts.Workdir, opts.TaskID)
	}
	if err != nil {
		return CriticRunResult{}, err
	}

	var orgRubric string
	if orgPackDir := ResolveOrgPackDir(opts.OrgPackDir, opts.Workdir, opts.Getenv); orgPackDir != "" {
		pack, packErr := policy.LoadOrgPack(orgPackDir)
		if packErr != nil {
			return CriticRunResult{}, packErr
		}
		if pack != nil {
			contract.ForbiddenPaths = policy.MergeForbiddenGlobs(pack.Policy.ForbiddenGlobs, contract.ForbiddenPaths)
			contract.RequiredChecks = policy.MergeRequiredChecks(pack.Policy.RequiredChecks, contract.RequiredChecks)
			orgRubric = pack.CriticRubric
		}
	}
	activeAcorn, err := LoadActiveAcorn(opts.Acorn, opts.Workdir, opts.OrgPackDir, opts.Getenv)
	if err != nil {
		return CriticRunResult{}, err
	}
	activeSpec, err := loadOptionalCriticSpec(opts.Workdir, opts.SpecPath)
	if err != nil {
		return CriticRunResult{}, err
	}

	baseRef := firstNonEmpty(strings.TrimSpace(opts.BaseRef), strings.TrimSpace(contract.BaseRef), "origin/main")
	headRef := firstNonEmpty(strings.TrimSpace(opts.HeadRef), "HEAD")
	baseSHA, err := gitRevParse(ctx, opts.Workdir, baseRef)
	if err != nil {
		return CriticRunResult{}, fmt.Errorf("resolve base_ref %q: %w", baseRef, err)
	}
	headSHA, err := gitRevParse(ctx, opts.Workdir, headRef)
	if err != nil {
		return CriticRunResult{}, fmt.Errorf("resolve head_ref %q: %w", headRef, err)
	}

	attempt := opts.Attempt
	if attempt <= 0 {
		existing, listErr := ListCriticVerdicts(opts.Workdir, contract.TaskID)
		if listErr != nil {
			return CriticRunResult{}, listErr
		}
		attempt = 1
		if len(existing) > 0 {
			attempt = existing[len(existing)-1].Attempt + 1
		}
	}

	diffSHA, diffText, err := computeDiffAndSHA(ctx, opts.Workdir, baseSHA, headSHA)
	if err != nil {
		return CriticRunResult{}, err
	}
	changedFiles, err := gitDiffNameOnly(ctx, opts.Workdir, baseSHA, headSHA)
	if err != nil {
		return CriticRunResult{}, err
	}
	diffU0, err := runGitOutput(ctx, opts.Workdir, "diff", "-U0", fmt.Sprintf("%s..%s", baseSHA, headSHA))
	if err != nil {
		return CriticRunResult{}, fmt.Errorf("git diff -U0: %w", err)
	}

	worktreeRoot := StateWorktreesDir(opts.Getenv)
	if sd := strings.TrimSpace(opts.StateDir); sd != "" {
		worktreeRoot = filepath.Join(sd, "worktrees")
	}
	if err := os.MkdirAll(worktreeRoot, 0o755); err != nil {
		return CriticRunResult{}, fmt.Errorf("create critic worktree root %s: %w", worktreeRoot, err)
	}
	tmpWorktree := filepath.Join(worktreeRoot, fmt.Sprintf("bsq-critic-%s-attempt-%d-%d", sanitiseToken(contract.TaskID), attempt, time.Now().UnixNano()))
	if err := addDetachedWorktree(ctx, opts.Workdir, tmpWorktree, headSHA); err != nil {
		return CriticRunResult{}, err
	}
	defer func() { _ = removeDetachedWorktree(opts.Workdir, tmpWorktree) }()

	layer1Findings, layer1Advisory, antiFalsify, evidenceCmds, err := runCriticLayer1(ctx, opts, cfg, contract, activeAcorn, activeSpec, tmpWorktree, baseSHA, headSHA, changedFiles, diffU0)
	if err != nil {
		return CriticRunResult{}, err
	}
	customRubric, err := LoadCriticRubric(opts.Workdir, cfg.Rubric)
	if err != nil {
		return CriticRunResult{}, err
	}
	var acornRubric, acornPersona string
	if activeAcorn != nil {
		acornRubric, acornPersona = activeAcorn.CriticRubric, FormatAcornPersonaOverlay(activeAcorn, policy.RoleCritic)
	}
	prompt := BuildCriticPromptWithRubric(contract, diffText, antiFalsify, layer1Findings, evidenceCmds, MergeAcornCriticRubric(orgRubric, acornRubric, customRubric))
	if activeSpec != nil {
		specSection := spec.FormatCriticContract(activeSpec) + "\n"
		if strings.Contains(prompt, "## Git Diff\n") {
			prompt = strings.Replace(prompt, "## Git Diff\n", specSection+"## Git Diff\n", 1)
		} else {
			prompt += "\n" + specSection
		}
	}
	if acornPersona != "" {
		prompt = acornPersona + "\n\n" + prompt
	}

	verdict, err := runCriticLayer2(ctx, opts, cfg, contract, tmpWorktree, baseSHA, headSHA, diffSHA, diffText, attempt, prompt, antiFalsify, layer1Findings, layer1Advisory, evidenceCmds)
	if err != nil {
		return CriticRunResult{}, err
	}

	verdict.SchemaVersion, verdict.TaskID, verdict.Attempt = VerdictSchemaVersion, contract.TaskID, attempt
	verdict.DiffSHA, verdict.BaseSHA, verdict.HeadSHA = diffSHA, baseSHA, headSHA
	verdict.DurationMs, verdict.AntiFalsification, verdict.CreatedAt = max(nowFn().Sub(startTime).Milliseconds(), 0), &antiFalsify, nowFn().UTC()
	verdict.CriticModel = firstNonEmpty(strings.TrimSpace(verdict.CriticModel), strings.TrimSpace(cfg.Model), cfg.Backend)
	if verdict.EvidenceCommands == nil {
		verdict.EvidenceCommands = []EvidenceCommand{}
	}
	if verdict.BlockingFindings == nil {
		verdict.BlockingFindings = []BlockingFinding{}
	}
	if err := WriteCriticVerdict(opts.Workdir, verdict); err != nil {
		return CriticRunResult{}, err
	}

	pane := firstNonEmpty(strings.TrimSpace(opts.Pane), "critic")
	appendGateLedgerEventBestEffort(opts.Workdir, "", 0o755, true, opts.Getenv, nil, ledger.EventCriticVerdict, opts.Session, pane, contract.TaskID, verdict)
	res := CriticRunResult{Verdict: verdict, VerdictPath: VerdictPath(opts.Workdir, contract.TaskID, attempt), Prompt: prompt, DetachedWorkdir: tmpWorktree}

	if verdict.Verdict == VerdictFail && int64(attempt) >= cfg.MaxAttempts {
		res.Escalated = true
		res.EscalationCard = FormatCriticEscalationCard(contract, verdict, int(cfg.MaxAttempts), opts.PRNumber)
		appendGateLedgerEventBestEffort(opts.Workdir, "", 0o755, true, opts.Getenv, nil, ledger.EventEscalationOpened, opts.Session, pane, contract.TaskID, map[string]any{
			"id": fmt.Sprintf("%s-attempt-%d", contract.TaskID, attempt), "pane": pane, "trigger": "critic_3_strike",
			"reason":  fmt.Sprintf("critic_3_strike: %s failed after %d/%d attempts", contract.TaskID, attempt, cfg.MaxAttempts),
			"task_id": contract.TaskID, "attempt": attempt, "diff_sha": diffSHA,
		})
	}
	return res, nil
}

func runCriticLayer1(ctx context.Context, opts CriticRunOptions, cfg CriticConfig, contract AcceptanceContract, activeAcorn *acorn.Acorn, activeSpec *spec.Spec, tmpWorktree, baseSHA, headSHA string, changedFiles []string, diffU0 string) ([]BlockingFinding, []AdvisoryFinding, AntiFalsificationSummary, []EvidenceCommand, error) {
	ownershipFindings := CheckPathOwnership(changedFiles, contract)
	if activeSpec != nil {
		for _, sf := range spec.CheckFiles(activeSpec, changedFiles) {
			ownershipFindings = append(ownershipFindings, BlockingFinding{
				Code: FindingOwnershipViolation, Severity: SeverityBlocking, Message: sf.Message,
				Remediation: "revert out-of-scope or denied file changes, or update .bsq/spec.json",
			})
		}
	}
	staticFindings := ScanDiffAntiFalsification(diffU0)
	revertEnabled := cfg.IsRevertCheck() && (activeAcorn == nil || activeAcorn.Manifest.Verify.EffectiveRevertCheck(activeAcorn.Manifest.ArtifactMode))
	revertSummary, revertFindings, revertEvidence, err := RunRevertCheck(ctx, tmpWorktree, baseSHA, headSHA, changedFiles, contract, revertEnabled, cfg.Timeout, opts.CheckRunner)
	if err != nil {
		return nil, nil, AntiFalsificationSummary{}, nil, err
	}

	checkResults, _ := RunChecks(ctx, contract.RequiredChecks, CheckRunOptions{Workdir: tmpWorktree, Timeout: cfg.Timeout, Runner: opts.CheckRunner})
	evidenceCmds := make([]EvidenceCommand, 0, len(checkResults)+len(revertEvidence))
	var checkFindings []BlockingFinding
	for _, r := range checkResults {
		evidenceCmds = append(evidenceCmds, EvidenceCommand{Command: r.Command, ExitCode: r.ExitCode, DurationMs: r.DurationMs, Summary: r.Summary})
		if !r.Passed {
			checkFindings = append(checkFindings, BlockingFinding{
				Code:        FindingCheckFailed,
				Message:     fmt.Sprintf("required check %q failed (exit %d): %s", r.Command, r.ExitCode, r.Summary),
				Remediation: fmt.Sprintf("fix failures reported by %q before re-running critic", r.Command),
			})
		}
	}
	evidenceCmds = append(evidenceCmds, revertEvidence...)

	var linterBlocking []BlockingFinding
	var layer1Advisory []AdvisoryFinding
	if !opts.SkipLinters {
		acornName := opts.Acorn
		if acornName == "" && activeAcorn != nil {
			acornName = activeAcorn.Manifest.Name
		}
		linterOpts := LinterRunOptions{
			Workdir: tmpWorktree, OrgPackDir: opts.OrgPackDir, Acorn: acornName,
			Files: changedFiles, ChangedOnly: len(changedFiles) > 0, Timeout: cfg.Timeout,
			Getenv: opts.Getenv, LookPath: opts.LinterLookPath,
		}
		var linterRes LinterSuiteResult
		if opts.LinterRunner != nil {
			linterRes, err = opts.LinterRunner(ctx, linterOpts)
		} else {
			linterRes, err = RunLinters(ctx, linterOpts)
		}
		if err != nil {
			return nil, nil, AntiFalsificationSummary{}, nil, fmt.Errorf("layer 1 linters failed: %w", err)
		}
		evidenceCmds = append(evidenceCmds, linterRes.Evidence...)
		linterBlocking, layer1Advisory = linterRes.BlockingFindings, linterRes.AdvisoryFindings
	}

	var layer1Findings []BlockingFinding
	for _, group := range [][]BlockingFinding{ownershipFindings, staticFindings, revertFindings, checkFindings, linterBlocking} {
		layer1Findings = append(layer1Findings, group...)
	}
	antiFalsify := AntiFalsificationSummary{
		StaticViolations: len(staticFindings), OwnershipViolations: len(ownershipFindings),
		RevertCheckRan: revertSummary.RevertCheckRan, RevertCheckPassed: revertSummary.RevertCheckPassed,
		RevertCheckOutcome: revertSummary.RevertCheckOutcome,
	}
	return layer1Findings, layer1Advisory, antiFalsify, evidenceCmds, nil
}

func runCriticLayer2(ctx context.Context, opts CriticRunOptions, cfg CriticConfig, contract AcceptanceContract, tmpWorktree, baseSHA, headSHA, diffSHA, diffText string, attempt int, prompt string, antiFalsify AntiFalsificationSummary, layer1Findings []BlockingFinding, layer1Advisory []AdvisoryFinding, evidenceCmds []EvidenceCommand) (CriticVerdict, error) {
	if len(layer1Findings) > 0 {
		return CriticVerdict{
			Verdict: VerdictFail, CriticModel: firstNonEmpty(strings.TrimSpace(cfg.Model), cfg.Backend),
			EvidenceCommands: evidenceCmds, BlockingFindings: layer1Findings, AdvisoryFindings: layer1Advisory,
		}, nil
	}
	schemaJSON := CriticVerdictJSONSchema()
	schemaFile, err := os.CreateTemp("", "bsq-critic-schema-*.json")
	if err != nil {
		return CriticVerdict{}, fmt.Errorf("create critic schema file: %w", err)
	}
	schemaPath := schemaFile.Name()
	defer func() { _ = os.Remove(schemaPath) }()
	if _, wErr := schemaFile.WriteString(schemaJSON); wErr != nil {
		_ = schemaFile.Close()
		return CriticVerdict{}, fmt.Errorf("write critic schema file: %w", wErr)
	}
	_ = schemaFile.Close()

	req := CriticLLMRequest{
		Workdir: tmpWorktree, Config: cfg, Contract: contract, BaseSHA: baseSHA, HeadSHA: headSHA,
		DiffSHA: diffSHA, DiffText: diffText, Attempt: attempt, Prompt: prompt, SchemaJSON: schemaJSON,
		SchemaPath: schemaPath, AntiFalsification: antiFalsify, EvidenceCommands: evidenceCmds,
	}
	llmCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	var verdict CriticVerdict
	if opts.LLMRunner != nil {
		verdict, err = opts.LLMRunner(llmCtx, req)
	} else {
		verdict, err = invokeCriticSubprocess(llmCtx, req)
	}
	if err != nil {
		return CriticVerdict{}, fmt.Errorf("layer 2 critic failed: %w", err)
	}
	verdict = normalizeVerdictFindings(verdict)
	if len(layer1Advisory) > 0 {
		verdict.AdvisoryFindings = append(append([]AdvisoryFinding(nil), layer1Advisory...), verdict.AdvisoryFindings...)
	}
	verdict.EvidenceCommands = mergeEvidenceCommands(evidenceCmds, verdict.EvidenceCommands)
	return verdict, nil
}

// DefaultCriticRubricText defines the standardised 6-axis Critic Review Rubric
// and BLOCKING vs ADVISORY severity tiers embedded in every zero-context Critic prompt.
const DefaultCriticRubricText = `## 6-Axis Critic Review Rubric
1. **Contract & Correctness (incl. Anti-Falsification):** Verify every AcceptanceContract requirement, positive and negative/error-path test coverage, and ensure no mocked core invariants or tautological assertions.
2. **Security & Trust Boundaries:** Validate untrusted inputs, path/command/shell boundaries, auth/privilege checks, and ensure no leaked secrets or credentials.
3. **Failure Boundaries, Concurrency & Resource Cleanup:** Check defer cleanup, -race safety, bounded timeouts/contexts, %w error wrapping, and no swallowed errors (_ = ...).
4. **DRY & Minimum Surface:** Reuse existing helpers, avoid duplicated logic, keep exports minimal, and avoid magic numbers.
5. **Maintainability & Readability:** Keep functions cohesive and single-purpose with shallow nesting and concise "why" comments rather than "what" comments.
6. **Repo Standards:** Follow repository coding conventions, naming/style, and edge-case test coverage.

## Severity Tiers (BLOCKING vs ADVISORY)
- **BLOCKING:** Concrete defects that violate the contract, correctness, security/trust boundaries, failure/concurrency/cleanup safety, or mandatory repo standards. Record in ` + "`blocking_findings`" + ` (severity ` + "`BLOCKING`" + `) and set ` + "`verdict`" + ` to ` + "`FAIL`" + `.
- **ADVISORY:** Non-blocking improvements, minor style/refactor notes, or follow-up observations that should not block merge. Record in ` + "`advisory_findings`" + ` (severity ` + "`ADVISORY`" + `); when ` + "`blocking_findings`" + ` is empty, set ` + "`verdict`" + ` to ` + "`PASS`" + `.`

// BuildCriticPrompt constructs the zero-context Critic prompt.
func BuildCriticPrompt(contract AcceptanceContract, diffText string, antiFalsify AntiFalsificationSummary, layer1Findings []BlockingFinding, evidence []EvidenceCommand) string {
	return BuildCriticPromptWithRubric(contract, diffText, antiFalsify, layer1Findings, evidence, "")
}

// BuildCriticPromptWithRubric constructs the zero-context Critic prompt with an optional custom rubric.
func BuildCriticPromptWithRubric(contract AcceptanceContract, diffText string, antiFalsify AntiFalsificationSummary, layer1Findings []BlockingFinding, evidence []EvidenceCommand, customRubric string) string {
	var b strings.Builder
	b.WriteString("You are the BorderSquirrel Zero-Context Adversarial Critic.\nEvaluate the implementation strictly against the AcceptanceContract, 6-Axis Rubric, and git diff below.\nVerify positive and negative/error-path test coverage for every behavioural assertion, and flag mocked core invariants or swallowed errors (`_ = ...`).\n\n")
	b.WriteString(DefaultCriticRubricText + "\n\n")
	if lspHint := formatLSPAvailabilityHint(""); lspHint != "" {
		b.WriteString(lspHint + "\n\n")
	}
	if trimmedRubric := strings.TrimSpace(customRubric); trimmedRubric != "" {
		if !strings.HasPrefix(trimmedRubric, policy.OrgRubricHeading) && !strings.HasPrefix(trimmedRubric, AcornRubricHeading) {
			b.WriteString(policy.RepoRubricHeading + "\n")
		}
		b.WriteString(trimmedRubric + "\n\n")
	}
	if antiFalsify.RevertCheckOutcome == RevertOutcomeInconclusiveAPIAddition {
		b.WriteString("IMPORTANT (Amendment 1.5): The deterministic revert-check returned `inconclusive_api_addition` because reverting production files caused a compile error on newly added symbols. Explicitly audit assertion quality on all newly added symbols in the diff.\n\n")
	}
	writeJSONBlock := func(heading string, v any) {
		raw, _ := json.MarshalIndent(v, "", "  ")
		b.WriteString("## " + heading + "\n```json\n")
		b.Write(raw)
		b.WriteString("\n```\n\n")
	}
	writeJSONBlock("AcceptanceContract", contract)
	writeJSONBlock("Layer 1 Anti-Falsification Summary", antiFalsify)
	if len(layer1Findings) > 0 {
		writeJSONBlock("Layer 1 Findings", layer1Findings)
	}
	writeJSONBlock("Required Check Evidence", evidence)
	b.WriteString("## Git Diff\n```diff\n" + diffText + "\n```\n")
	return b.String()
}

// FormatCriticEscalationCard formats the mandatory 4-line Escalation Card.
func FormatCriticEscalationCard(contract AcceptanceContract, verdict CriticVerdict, maxAttempts int, prNumber int) string {
	prLabel := "unassigned"
	if prNumber > 0 {
		prLabel = fmt.Sprintf("PR #%d", prNumber)
	}
	checkSummary := "none"
	if len(verdict.EvidenceCommands) > 0 {
		parts := make([]string, 0, len(verdict.EvidenceCommands))
		for _, ev := range verdict.EvidenceCommands {
			parts = append(parts, fmt.Sprintf("%s (exit %d: %s)", ev.Command, ev.ExitCode, ev.Summary))
		}
		checkSummary = strings.Join(parts, "; ")
	}
	topFinding := "assertion unmet"
	if len(verdict.BlockingFindings) > 0 {
		topFinding = fmt.Sprintf("%s: %s", verdict.BlockingFindings[0].Code, verdict.BlockingFindings[0].Message)
	}
	return strings.Join([]string{
		fmt.Sprintf("[escalate] critic-exhausted (%s, attempt %d/%d)", contract.TaskID, verdict.Attempt, maxAttempts),
		fmt.Sprintf("1. **Why this needs your approval:** `critic_3_strike` — task %q failed %d/%d critic attempts (%s)", contract.TaskID, verdict.Attempt, maxAttempts, topFinding),
		fmt.Sprintf("2. **Blast radius:** %s, diff_sha `%s`, %d blocking finding(s), owned_paths: %s", prLabel, verdict.DiffSHA, len(verdict.BlockingFindings), strings.Join(contract.OwnedPaths, ", ")),
		fmt.Sprintf("3. **Verification status:** %s", checkSummary),
		"4. **Decision needed & CTO recommendation:** Review blocking findings and either narrow scope/fix or override; CTO recommends inspecting latest verdict receipt before retrying.",
	}, "\n")
}

func invokeCriticSubprocess(ctx context.Context, req CriticLLMRequest) (CriticVerdict, error) {
	cmd := BuildAgyCriticCommand(ctx, req.Workdir, req.SchemaPath, req.Prompt, req.Config)
	if strings.EqualFold(strings.TrimSpace(req.Config.Backend), "claude") {
		cmd = BuildClaudeCriticCommand(ctx, req.Workdir, req.SchemaJSON, req.Prompt, req.Config)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return CriticVerdict{}, fmt.Errorf("critic command %s: %w (%s)", cmd.Path, err, strings.TrimSpace(stderr.String()))
	}
	return parseCriticLLMOutput(stdout.Bytes())
}

func parseCriticLLMOutput(raw []byte) (CriticVerdict, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return CriticVerdict{}, errors.New("empty critic LLM output")
	}
	tryParse := func(b []byte) (CriticVerdict, bool) {
		var v CriticVerdict
		err := json.Unmarshal(b, &v)
		return v, err == nil && (v.Verdict == VerdictPass || v.Verdict == VerdictFail)
	}
	if v, ok := tryParse(trimmed); ok {
		return normalizeVerdictFindings(v), nil
	}
	var wrapper struct {
		StructuredOutput json.RawMessage `json:"structured_output"`
		Result, Response string
	}
	if json.Unmarshal(trimmed, &wrapper) == nil {
		if len(wrapper.StructuredOutput) > 0 {
			if v, ok := tryParse(wrapper.StructuredOutput); ok {
				return normalizeVerdictFindings(v), nil
			}
		}
		for _, c := range []string{wrapper.Result, wrapper.Response} {
			if s := strings.TrimSpace(c); s != "" {
				if v, ok := tryParse([]byte(s)); ok {
					return normalizeVerdictFindings(v), nil
				}
			}
		}
	}
	return CriticVerdict{}, fmt.Errorf("unable to parse critic verdict JSON from LLM output")
}

func normalizeVerdictFindings(v CriticVerdict) CriticVerdict {
	var blocking []BlockingFinding
	advisory := append([]AdvisoryFinding(nil), v.AdvisoryFindings...)
	for _, f := range v.BlockingFindings {
		if strings.EqualFold(string(f.Severity), string(SeverityAdvisory)) {
			f.Severity = SeverityAdvisory
			advisory = append(advisory, f)
		} else {
			blocking = append(blocking, f)
		}
	}
	for i := range advisory {
		if advisory[i].Severity == "" {
			advisory[i].Severity = SeverityAdvisory
		}
	}
	v.BlockingFindings, v.AdvisoryFindings = blocking, advisory
	if len(v.BlockingFindings) > 0 {
		v.Verdict = VerdictFail
	} else if len(v.AdvisoryFindings) > 0 {
		v.Verdict = VerdictPass
	}
	return v
}

func mergeEvidenceCommands(base, extra []EvidenceCommand) []EvidenceCommand {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base))
	out := make([]EvidenceCommand, 0, len(base)+len(extra))
	for _, ev := range base {
		seen[ev.Command] = struct{}{}
		out = append(out, ev)
	}
	for _, ev := range extra {
		if _, ok := seen[ev.Command]; !ok {
			out = append(out, ev)
		}
	}
	return out
}

func appendGateLedgerEventBestEffort(workdir, ledgerDir string, mkdirPerm os.FileMode, requireExistingOrSession bool, getenv func(string) string, nowFn func() time.Time, evType ledger.EventType, session, pane, taskID string, payload any) {
	if ledgerDir == "" {
		if strings.TrimSpace(workdir) == "" {
			return
		}
		ledgerDir = ResolveLedgerDir(workdir)
	}
	if info, err := os.Stat(ledgerDir); err != nil || !info.IsDir() {
		if (requireExistingOrSession && strings.TrimSpace(session) == "") || os.MkdirAll(ledgerDir, mkdirPerm) != nil {
			return
		}
	}
	store, _, err := ledger.Open(ledger.Options{
		Dir:          ledgerDir,
		Fsync:        ledger.ParseFsyncPolicy(ResolveStringConfig("", workdir, EnvLedgerFsync, DefaultLedgerFsync, getenv)),
		CompactEvery: int(ResolveInt64Config(0, workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, getenv)),
		Now:          nowFn,
	})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		rawPayload = []byte("{}")
	}
	_, _ = store.Append(ledger.Envelope{Type: evType, Session: session, Pane: pane, TaskID: taskID, Payload: rawPayload})
}

func runGitOutput(ctx context.Context, workdir string, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workdir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func gitRevParse(ctx context.Context, workdir, ref string) (string, error) {
	out, err := runGitOutput(ctx, workdir, "rev-parse", ref)
	return strings.TrimSpace(out), err
}

func gitDiffNameOnly(ctx context.Context, workdir, baseSHA, headSHA string) ([]string, error) {
	out, err := runGitOutput(ctx, workdir, "diff", "--name-only", fmt.Sprintf("%s..%s", baseSHA, headSHA))
	if err != nil {
		return nil, fmt.Errorf("git diff --name-only: %w", err)
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			files = append(files, trimmed)
		}
	}
	return files, nil
}

func addDetachedWorktree(ctx context.Context, repoDir, tmpWorktree, headSHA string) error {
	if _, err := runGitOutput(ctx, repoDir, "worktree", "add", "--detach", tmpWorktree, headSHA); err != nil {
		return fmt.Errorf("git worktree add --detach %s %s: %w", tmpWorktree, headSHA, err)
	}
	return nil
}

func removeDetachedWorktree(repoDir, tmpWorktree string) error {
	err := exec.Command("git", "-C", repoDir, "worktree", "remove", "--force", tmpWorktree).Run()
	rmErr := os.RemoveAll(tmpWorktree)
	if err != nil {
		return err
	}
	return rmErr
}

func sanitiseToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "task"
	}
	return b.String()
}

type RecordCriticVerdictOptions struct {
	Workdir, TaskID, Summary, Model, DiffSHA, Session, Pane string
	PR, Bounces                                             int
	Verdict                                                 CriticVerdictStatus
	Getenv                                                  func(string) string
	Now                                                     func() time.Time
}

type RecordCriticVerdictResult struct {
	TaskID       string          `json:"task_id"`
	Verdict      CriticVerdict   `json:"verdict"`
	VerdictPaths []string        `json:"verdict_paths"`
	Recorded     []CriticVerdict `json:"recorded"`
}

// RecordCriticVerdict validates, persists `.bsq/verdicts/` JSON receipt(s), and appends CRITIC_VERDICT events.
func RecordCriticVerdict(opts RecordCriticVerdictOptions) (RecordCriticVerdictResult, error) {
	wd := firstNonEmpty(strings.TrimSpace(opts.Workdir), ".")
	taskID := strings.TrimSpace(opts.TaskID)
	if taskID == "" && opts.PR > 0 {
		taskID = fmt.Sprintf("pr-%d", opts.PR)
	}
	if taskID == "" {
		return RecordCriticVerdictResult{}, errors.New("critic record requires --pr <N> or --task-id <id>")
	}
	if !taskIDRe.MatchString(taskID) {
		return RecordCriticVerdictResult{}, fmt.Errorf("invalid task_id %q: must match ^[a-zA-Z0-9._-]+$", taskID)
	}
	verdict := CriticVerdictStatus(strings.ToUpper(strings.TrimSpace(string(opts.Verdict))))
	if verdict != VerdictPass && verdict != VerdictFail {
		return RecordCriticVerdictResult{}, fmt.Errorf("invalid --verdict %q: must be PASS or FAIL", opts.Verdict)
	}
	if opts.Bounces < 0 {
		return RecordCriticVerdictResult{}, fmt.Errorf("invalid --bounces %d: must be >= 0", opts.Bounces)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	diffSHA := strings.ToLower(strings.TrimSpace(opts.DiffSHA))
	if !diffSHARe.MatchString(diffSHA) {
		if cand, err := gitRevParse(context.Background(), wd, "HEAD"); err == nil && diffSHARe.MatchString(strings.ToLower(cand)) {
			diffSHA = strings.ToLower(cand)
		}
	}
	if !diffSHARe.MatchString(diffSHA) {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%d", taskID, verdict, now.UnixNano())))
		diffSHA = hex.EncodeToString(sum[:])
	}

	model := firstNonEmpty(strings.TrimSpace(opts.Model), "manual")
	summary := firstNonEmpty(strings.TrimSpace(opts.Summary), fmt.Sprintf("Recorded %s verdict", verdict))
	baseAttempt := 1
	if existing, err := ListCriticVerdicts(wd, taskID); err == nil && len(existing) > 0 {
		baseAttempt = existing[len(existing)-1].Attempt + 1
	}
	pane := firstNonEmpty(strings.TrimSpace(opts.Pane), "critic")

	var recorded []CriticVerdict
	var paths []string
	persist := func(status CriticVerdictStatus, attempt int, createdAt time.Time, blocking []BlockingFinding, advisory []AdvisoryFinding) (CriticVerdict, error) {
		if blocking == nil {
			blocking = []BlockingFinding{}
		}
		v := CriticVerdict{
			SchemaVersion: VerdictSchemaVersion, TaskID: taskID, Verdict: status, Attempt: attempt, DiffSHA: diffSHA,
			CriticModel: model, EvidenceCommands: []EvidenceCommand{}, BlockingFindings: blocking, AdvisoryFindings: advisory, CreatedAt: createdAt,
		}
		if err := WriteCriticVerdict(wd, v); err != nil {
			return CriticVerdict{}, err
		}
		appendGateLedgerEventBestEffort(wd, "", 0o755, true, opts.Getenv, nil, ledger.EventCriticVerdict, opts.Session, pane, taskID, v)
		recorded = append(recorded, v)
		paths = append(paths, VerdictPath(wd, taskID, attempt))
		return v, nil
	}

	if verdict == VerdictPass && opts.Bounces > 0 {
		for i := 0; i < opts.Bounces; i++ {
			if _, err := persist(VerdictFail, baseAttempt+i, now.Add(-time.Duration(opts.Bounces-i)*time.Second), []BlockingFinding{{
				Code: FindingAssertionUnmet, Severity: SeverityBlocking, Message: summary, Remediation: "Address critic bounce feedback",
			}}, nil); err != nil {
				return RecordCriticVerdictResult{}, err
			}
		}
		baseAttempt += opts.Bounces
	}

	var blocking []BlockingFinding
	var advisory []AdvisoryFinding
	if verdict == VerdictFail {
		blocking = []BlockingFinding{{Code: FindingAssertionUnmet, Severity: SeverityBlocking, Message: summary, Remediation: "Address critic findings"}}
	} else if summary != "" {
		advisory = []AdvisoryFinding{{Code: "RECORDED_SUMMARY", Severity: SeverityAdvisory, Message: summary, Remediation: "None"}}
	}
	finalV, err := persist(verdict, baseAttempt, now, blocking, advisory)
	if err != nil {
		return RecordCriticVerdictResult{}, err
	}
	return RecordCriticVerdictResult{TaskID: taskID, Verdict: finalV, VerdictPaths: paths, Recorded: recorded}, nil
}

func loadOptionalCriticSpec(workdir, explicitPath string) (*spec.Spec, error) {
	path := strings.TrimSpace(explicitPath)
	explicit := path != ""
	if !explicit {
		candidate := filepath.Join(workdir, spec.DefaultRelPath)
		if info, err := os.Stat(candidate); err != nil || info.IsDir() {
			return nil, nil
		}
		path = candidate
	}
	s, err := spec.Load(path)
	if err != nil {
		return nil, err
	}
	if rep := spec.Validate(s, spec.ValidateOptions{}); !rep.Valid {
		if explicit {
			return nil, fmt.Errorf("spec %s failed validation (%d blocking finding(s))", path, len(rep.Blocking))
		}
		return nil, nil
	}
	return s, nil
}
