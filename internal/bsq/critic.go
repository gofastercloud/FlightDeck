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

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/spec"
)

const (
	// ContractSchemaVersion is the current AcceptanceContract schema version.
	ContractSchemaVersion = "1.0"
	// VerdictSchemaVersion is the current CriticVerdict schema version.
	VerdictSchemaVersion = "1.0"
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

// Revert-check outcome constants per RFC-001 Section 3.3 & Amendment 1.5.
const (
	RevertOutcomePass                    = "pass"
	RevertOutcomeFail                    = "fail"
	RevertOutcomeInconclusiveAPIAddition = "inconclusive_api_addition"
	RevertOutcomeSkipped                 = "skipped"
)

// Blocking finding codes emitted by Layer 1 and Layer 2 critic checks.
const (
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

// BehavioralAssertion defines a single verifiable behavioural requirement.
// Exact JSON key `behavioral_assertions` and Go identifier `BehavioralAssertions`
// are preserved for RFC-001 schema compatibility.
type BehavioralAssertion struct {
	ID               string `json:"id"`
	Description      string `json:"description"`
	VerificationHint string `json:"verification_hint"`
}

// AcceptanceContract defines the CTO-authored acceptance criteria for a task.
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

// EvidenceCommand records a deterministic verification command executed by the critic.
type EvidenceCommand struct {
	Command    string `json:"command"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Summary    string `json:"summary"`
}

// BlockingFinding describes a concrete defect or anti-falsification failure.
type BlockingFinding struct {
	Code        string          `json:"code"`
	Severity    FindingSeverity `json:"severity,omitempty"`
	File        string          `json:"file"`
	Line        int             `json:"line"`
	Message     string          `json:"message"`
	Remediation string          `json:"remediation"`
}

// AdvisoryFinding describes a non-blocking observation or follow-up note.
type AdvisoryFinding = BlockingFinding

// AntiFalsificationSummary records Layer 1 deterministic anti-falsification outcomes.
type AntiFalsificationSummary struct {
	StaticViolations    int    `json:"static_violations"`
	OwnershipViolations int    `json:"ownership_violations"`
	RevertCheckRan      bool   `json:"revert_check_ran"`
	RevertCheckPassed   bool   `json:"revert_check_passed"`
	RevertCheckOutcome  string `json:"revert_check_outcome"`
}

// CriticVerdict is the persisted receipt produced by a critic pass.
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

// ValidateAcceptanceContract validates c against RFC-001 Section 3.3.
func ValidateAcceptanceContract(c AcceptanceContract) error {
	if c.SchemaVersion != ContractSchemaVersion {
		return fmt.Errorf("acceptance contract schema_version %q != %q", c.SchemaVersion, ContractSchemaVersion)
	}
	if !taskIDRe.MatchString(c.TaskID) {
		return fmt.Errorf("acceptance contract task_id %q must match ^[a-zA-Z0-9._-]+$", c.TaskID)
	}
	if strings.TrimSpace(c.Goal) == "" {
		return errors.New("acceptance contract goal must not be empty")
	}
	if len(c.OwnedPaths) == 0 {
		return errors.New("acceptance contract owned_paths must contain at least one pattern")
	}
	for i, p := range c.OwnedPaths {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("acceptance contract owned_paths[%d] must not be empty", i)
		}
	}
	if len(c.RequiredChecks) == 0 {
		return errors.New("acceptance contract required_checks must contain at least one command")
	}
	for i, cmd := range c.RequiredChecks {
		if strings.TrimSpace(cmd) == "" {
			return fmt.Errorf("acceptance contract required_checks[%d] must not be empty", i)
		}
	}
	if len(c.BehavioralAssertions) == 0 {
		return errors.New("acceptance contract behavioral_assertions must contain at least one item")
	}
	for i, a := range c.BehavioralAssertions {
		if strings.TrimSpace(a.ID) == "" {
			return fmt.Errorf("acceptance contract behavioral_assertions[%d].id must not be empty", i)
		}
		if strings.TrimSpace(a.Description) == "" {
			return fmt.Errorf("acceptance contract behavioral_assertions[%d].description must not be empty", i)
		}
		if strings.TrimSpace(a.VerificationHint) == "" {
			return fmt.Errorf("acceptance contract behavioral_assertions[%d].verification_hint must not be empty", i)
		}
	}
	return nil
}

// ValidateCriticVerdict validates v against RFC-001 Section 3.3.
func ValidateCriticVerdict(v CriticVerdict) error {
	if v.SchemaVersion != VerdictSchemaVersion {
		return fmt.Errorf("critic verdict schema_version %q != %q", v.SchemaVersion, VerdictSchemaVersion)
	}
	if strings.TrimSpace(v.TaskID) == "" {
		return errors.New("critic verdict task_id must not be empty")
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
		if strings.TrimSpace(ev.Command) == "" {
			return fmt.Errorf("critic verdict evidence_commands[%d].command must not be empty", i)
		}
		if strings.TrimSpace(ev.Summary) == "" {
			return fmt.Errorf("critic verdict evidence_commands[%d].summary must not be empty", i)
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
	if v.AntiFalsification != nil {
		af := v.AntiFalsification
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
	if strings.TrimSpace(f.Code) == "" {
		return fmt.Errorf("critic verdict %s[%d].code must not be empty", field, idx)
	}
	if f.Severity != "" && f.Severity != SeverityBlocking && f.Severity != SeverityAdvisory {
		return fmt.Errorf("critic verdict %s[%d].severity %q must be BLOCKING or ADVISORY", field, idx, f.Severity)
	}
	if f.Line < 0 {
		return fmt.Errorf("critic verdict %s[%d].line must be >= 0", field, idx)
	}
	if strings.TrimSpace(f.Message) == "" {
		return fmt.Errorf("critic verdict %s[%d].message must not be empty", field, idx)
	}
	if strings.TrimSpace(f.Remediation) == "" {
		return fmt.Errorf("critic verdict %s[%d].remediation must not be empty", field, idx)
	}
	return nil
}

// CriticVerdictJSONSchema returns the Draft 2020-12 JSON schema for CriticVerdict.
func CriticVerdictJSONSchema() string {
	return `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "FlightDeckCriticVerdict",
  "type": "object",
  "additionalProperties": false,
  "required": [
    "schema_version",
    "task_id",
    "verdict",
    "attempt",
    "evidence_commands",
    "blocking_findings",
    "diff_sha",
    "critic_model",
    "duration_ms"
  ],
  "properties": {
    "schema_version": { "type": "string", "const": "1.0" },
    "task_id": { "type": "string" },
    "verdict": { "type": "string", "enum": ["PASS", "FAIL"] },
    "attempt": { "type": "integer", "minimum": 1 },
    "diff_sha": { "type": "string", "pattern": "^[a-f0-9]{40,64}$" },
    "base_sha": { "type": "string" },
    "head_sha": { "type": "string" },
    "critic_model": { "type": "string" },
    "duration_ms": { "type": "integer", "minimum": 0 },
    "evidence_commands": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["command", "exit_code", "summary"],
        "properties": {
          "command": { "type": "string" },
          "exit_code": { "type": "integer" },
          "duration_ms": { "type": "integer" },
          "summary": { "type": "string" }
        }
      }
    },
    "blocking_findings": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["code", "file", "line", "message", "remediation"],
        "properties": {
          "code": { "type": "string" },
          "severity": { "type": "string", "enum": ["BLOCKING", "ADVISORY"] },
          "file": { "type": "string" },
          "line": { "type": "integer", "minimum": 0 },
          "message": { "type": "string" },
          "remediation": { "type": "string" }
        }
      }
    },
    "advisory_findings": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["code", "file", "line", "message", "remediation"],
        "properties": {
          "code": { "type": "string" },
          "severity": { "type": "string", "enum": ["BLOCKING", "ADVISORY"] },
          "file": { "type": "string" },
          "line": { "type": "integer", "minimum": 0 },
          "message": { "type": "string" },
          "remediation": { "type": "string" }
        }
      }
    },
    "anti_falsification": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "static_violations": { "type": "integer", "minimum": 0 },
        "ownership_violations": { "type": "integer", "minimum": 0 },
        "revert_check_ran": { "type": "boolean" },
        "revert_check_passed": { "type": "boolean" },
        "revert_check_outcome": { "type": "string", "enum": ["pass", "fail", "inconclusive_api_addition", "skipped"] }
      }
    },
    "created_at": { "type": "string", "format": "date-time" }
  }
}`
}

// ContractPath returns `.bsq/contracts/<task-id>.json` under workdir.
func ContractPath(workdir, taskID string) string {
	return ResolveRepoStatePath(workdir, "contracts", taskID+".json")
}

// VerdictPath returns `.bsq/verdicts/<task-id>-attempt-<N>.json` under workdir.
func VerdictPath(workdir, taskID string, attempt int) string {
	return ResolveRepoStatePath(workdir, "verdicts", fmt.Sprintf("%s-attempt-%d.json", taskID, attempt))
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
	return writeJSONAtomic(ContractPath(workdir, c.TaskID), c, 0o644)
}

// LoadAcceptanceContract reads and validates the AcceptanceContract for taskID.
func LoadAcceptanceContract(workdir, taskID string) (AcceptanceContract, error) {
	if !taskIDRe.MatchString(taskID) {
		return AcceptanceContract{}, fmt.Errorf("invalid task_id %q", taskID)
	}
	data, err := os.ReadFile(ContractPath(workdir, taskID))
	if err != nil {
		return AcceptanceContract{}, err
	}
	var c AcceptanceContract
	if err := json.Unmarshal(data, &c); err != nil {
		return AcceptanceContract{}, fmt.Errorf("parse acceptance contract: %w", err)
	}
	if err := ValidateAcceptanceContract(c); err != nil {
		return AcceptanceContract{}, err
	}
	return c, nil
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
	return writeJSONAtomic(VerdictPath(workdir, v.TaskID, v.Attempt), v, 0o644)
}

// LoadCriticVerdict reads and validates a single CriticVerdict attempt receipt.
func LoadCriticVerdict(workdir, taskID string, attempt int) (CriticVerdict, error) {
	if !taskIDRe.MatchString(taskID) {
		return CriticVerdict{}, fmt.Errorf("invalid task_id %q", taskID)
	}
	if attempt < 1 {
		return CriticVerdict{}, fmt.Errorf("invalid attempt %d", attempt)
	}
	data, err := os.ReadFile(VerdictPath(workdir, taskID, attempt))
	if err != nil {
		return CriticVerdict{}, err
	}
	var v CriticVerdict
	if err := json.Unmarshal(data, &v); err != nil {
		return CriticVerdict{}, fmt.Errorf("parse critic verdict: %w", err)
	}
	if err := ValidateCriticVerdict(v); err != nil {
		return CriticVerdict{}, err
	}
	return v, nil
}

// ListCriticVerdicts returns all valid persisted verdicts for taskID sorted by attempt ascending.
func ListCriticVerdicts(workdir, taskID string) ([]CriticVerdict, error) {
	if !taskIDRe.MatchString(taskID) {
		return nil, fmt.Errorf("invalid task_id %q", taskID)
	}
	dir := ResolveRepoStatePath(workdir, "verdicts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	prefix := taskID + "-attempt-"
	const suffix = ".json"
	var verdicts []CriticVerdict
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		numStr := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		attempt, convErr := strconv.Atoi(numStr)
		if convErr != nil || attempt < 1 {
			continue
		}
		v, loadErr := LoadCriticVerdict(workdir, taskID, attempt)
		if loadErr != nil {
			return nil, loadErr
		}
		verdicts = append(verdicts, v)
	}
	sort.Slice(verdicts, func(i, j int) bool {
		return verdicts[i].Attempt < verdicts[j].Attempt
	})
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

func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal JSON for %s: %w", path, err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", tmpPath, path, err)
	}
	cleanup = false
	return nil
}

// CriticConfig holds resolved settings for the zero-context adversarial critic.
type CriticConfig struct {
	Enabled     *bool
	MaxAttempts int64
	Backend     string
	Model       string
	Effort      string
	Timeout     time.Duration
	RevertCheck *bool
	Rubric      string
}

// IsEnabled reports whether the critic pass is enabled.
func (c CriticConfig) IsEnabled() bool {
	if c.Enabled == nil {
		return DefaultCriticEnabled
	}
	return *c.Enabled
}

// IsRevertCheck reports whether the deterministic revert check is enabled.
func (c CriticConfig) IsRevertCheck() bool {
	if c.RevertCheck == nil {
		return DefaultCriticRevertCheck
	}
	return *c.RevertCheck
}

// ResolveCriticConfig resolves all critic configuration settings with the
// standard BorderSquirrel precedence: explicit -> env -> bsq.env -> .bsq.env -> defaults.
func ResolveCriticConfig(workdir string, explicit CriticConfig, getenv func(string) string) CriticConfig {
	enabled := ResolveBoolConfig(explicit.Enabled, workdir, EnvCriticEnabled, DefaultCriticEnabled, getenv)
	revertCheck := ResolveBoolConfig(explicit.RevertCheck, workdir, EnvCriticRevertCheck, DefaultCriticRevertCheck, getenv)
	var explicitTimeout *time.Duration
	if explicit.Timeout > 0 {
		t := explicit.Timeout
		explicitTimeout = &t
	}
	return CriticConfig{
		Enabled:     &enabled,
		MaxAttempts: ResolveInt64Config(explicit.MaxAttempts, workdir, EnvCriticMaxAttempts, DefaultCriticMaxAttempts, getenv),
		Backend:     ResolveStringConfig(explicit.Backend, workdir, EnvCriticBackend, DefaultCriticBackend, getenv),
		Model:       ResolveStringConfig(explicit.Model, workdir, EnvCriticModel, DefaultCriticModel, getenv),
		Effort:      ResolveStringConfig(explicit.Effort, workdir, EnvCriticEffort, DefaultCriticEffort, getenv),
		Timeout:     ResolveDurationConfig(explicitTimeout, workdir, EnvCriticTimeout, DefaultCriticTimeout, false, getenv),
		RevertCheck: &revertCheck,
		Rubric:      ResolveStringConfig(explicit.Rubric, workdir, EnvCriticRubric, DefaultCriticRubric, getenv),
	}
}

const rubricTruncatedSuffix = "\n\n[truncated: custom critic rubric exceeded 16 KB limit]"

// LoadCriticRubric reads an optional per-repo custom critic rubric file,
// capping its size at MaxCriticRubricBytes (16 KB) and returning "" when missing.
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

	return readBoundedRubricFile(f, p)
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
	effort := strings.TrimSpace(cfg.Effort)
	if effort == "" {
		effort = DefaultCriticEffort
	}

	args := []string{
		"-p",
		"--output-format", "json",
		"--json-schema", schemaFile,
	}
	if m := strings.TrimSpace(cfg.Model); m != "" {
		args = append(args, "--model", m)
	}
	args = append(args,
		"--effort", effort,
		"--mode", "plan",
		"--disable-slash-commands",
		"--new-project",
		"--sandbox",
		"--print-timeout", timeout.String(),
		prompt,
	)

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

// BuildClaudeCriticCommand builds the Amendment 1.4 strict headless `claude -p`
// critic command, enforcing `BSQ_ROLE=critic` in cmd.Env and timeout via
// exec.CommandContext.
func BuildClaudeCriticCommand(ctx context.Context, workdir, schemaJSON, prompt string, cfg CriticConfig) *exec.Cmd {
	if ctx == nil {
		ctx = context.Background()
	}
	args := []string{
		"-p",
		"--output-format", "json",
		"--no-session-persistence",
		"--permission-mode", "dontAsk",
		"--json-schema", schemaJSON,
	}
	if m := strings.TrimSpace(cfg.Model); m != "" {
		args = append(args, "--model", m)
	}
	args = append(args,
		"--tools", "Read,Grep,Glob,Bash",
		"--disallowedTools", "Edit,Write,MultiEdit,NotebookEdit,Agent",
		"--max-turns", "12",
		prompt,
	)

	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = workdir
	cmd.Env = withEnvOverride(os.Environ(), "BSQ_ROLE", "critic")
	return cmd
}

func withEnvOverride(base []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	out = append(out, prefix+val)
	return out
}

// ComputeDiffSHA computes the lowercase hex SHA-256 of `git diff <baseRef>..<headRef>`.
func ComputeDiffSHA(ctx context.Context, workdir, baseRef, headRef string) (string, error) {
	sha, _, err := computeDiffAndSHA(ctx, workdir, baseRef, headRef)
	return sha, err
}

func computeDiffAndSHA(ctx context.Context, workdir, baseRef, headRef string) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "diff", fmt.Sprintf("%s..%s", baseRef, headRef))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("git diff %s..%s: %w (%s)", baseRef, headRef, err, strings.TrimSpace(stderr.String()))
	}
	sum := sha256.Sum256(stdout.Bytes())
	return hex.EncodeToString(sum[:]), stdout.String(), nil
}

// VerifyVerdictFreshness recomputes diff_sha for <baseRef>..<headRef> and
// returns a STALE_VERDICT error if it does not match verdict.DiffSHA.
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

// CriticLLMRequest carries the zero-context inputs passed to the Layer 2 LLM Critic.
type CriticLLMRequest struct {
	Workdir           string
	Config            CriticConfig
	Contract          AcceptanceContract
	BaseSHA           string
	HeadSHA           string
	DiffSHA           string
	DiffText          string
	Attempt           int
	Prompt            string
	SchemaJSON        string
	SchemaPath        string
	AntiFalsification AntiFalsificationSummary
	EvidenceCommands  []EvidenceCommand
}

// CriticRunOptions configures RunCritic.
type CriticRunOptions struct {
	Workdir        string
	TaskID         string
	Contract       *AcceptanceContract
	BaseRef        string
	HeadRef        string
	Attempt        int
	PRNumber       int
	Session        string
	Pane           string
	Config         CriticConfig
	OrgPackDir     string
	Acorn          string
	SpecPath       string // Optional path to .bsq/spec.json (auto-detected under Workdir if empty).
	StateDir       string // Optional override for detached worktree state root (defaults to StateWorktreesDir).
	SkipLinters    bool
	Getenv         func(string) string
	Now            func() time.Time
	CheckRunner    func(ctx context.Context, workdir, cmdStr string, env []string) (output []byte, exitCode int, err error)
	LinterLookPath func(string) (string, error)
	LinterRunner   func(ctx context.Context, opts LinterRunOptions) (LinterSuiteResult, error)
	LLMRunner      func(ctx context.Context, req CriticLLMRequest) (CriticVerdict, error)
}

// CriticRunResult captures the persisted verdict and escalation metadata from RunCritic.
type CriticRunResult struct {
	Verdict         CriticVerdict
	VerdictPath     string
	Prompt          string
	DetachedWorkdir string
	Escalated       bool
	EscalationCard  string
}

// RunCritic executes the P1.1 Zero-Context Adversarial Critic pass:
// materialises a detached worktree at headSHA, runs Layer 1 anti-falsification
// and required_checks, invokes Layer 2 LLM Critic unless Layer 1 fast-fails,
// persists the verdict receipt, records ledger events, and formats the K=3
// escalation card when attempts are exhausted.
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
	if opts.Contract != nil {
		contract = *opts.Contract
		if err := ValidateAcceptanceContract(contract); err != nil {
			return CriticRunResult{}, err
		}
	} else {
		loaded, err := LoadAcceptanceContract(opts.Workdir, opts.TaskID)
		if err != nil {
			return CriticRunResult{}, err
		}
		contract = loaded
	}

	var orgRubric string
	if orgPackDir := ResolveOrgPackDir(opts.OrgPackDir, opts.Workdir, opts.Getenv); orgPackDir != "" {
		pack, packErr := LoadOrgPack(orgPackDir)
		if packErr != nil {
			return CriticRunResult{}, packErr
		}
		if pack != nil {
			contract.ForbiddenPaths = MergeForbiddenGlobs(pack.Policy.ForbiddenGlobs, contract.ForbiddenPaths)
			contract.RequiredChecks = MergeRequiredChecks(pack.Policy.RequiredChecks, contract.RequiredChecks)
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

	baseRef := strings.TrimSpace(opts.BaseRef)
	if baseRef == "" {
		baseRef = strings.TrimSpace(contract.BaseRef)
	}
	if baseRef == "" {
		baseRef = "origin/main"
	}
	headRef := strings.TrimSpace(opts.HeadRef)
	if headRef == "" {
		headRef = "HEAD"
	}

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
	diffU0, err := gitDiffZeroContext(ctx, opts.Workdir, baseSHA, headSHA)
	if err != nil {
		return CriticRunResult{}, err
	}

	worktreeRoot := StateWorktreesDir(opts.Getenv)
	if strings.TrimSpace(opts.StateDir) != "" {
		worktreeRoot = filepath.Join(strings.TrimSpace(opts.StateDir), "worktrees")
	}
	if err := os.MkdirAll(worktreeRoot, 0o755); err != nil {
		return CriticRunResult{}, fmt.Errorf("create critic worktree root %s: %w", worktreeRoot, err)
	}
	tmpWorktree := filepath.Join(
		worktreeRoot,
		fmt.Sprintf("flightdeck-critic-%s-attempt-%d-%d", sanitiseToken(contract.TaskID), attempt, time.Now().UnixNano()),
	)
	if err := addDetachedWorktree(ctx, opts.Workdir, tmpWorktree, headSHA); err != nil {
		return CriticRunResult{}, err
	}
	defer func() {
		_ = removeDetachedWorktree(opts.Workdir, tmpWorktree)
	}()

	ownershipFindings := CheckPathOwnership(changedFiles, contract)
	if activeSpec != nil {
		for _, sf := range spec.CheckFiles(activeSpec, changedFiles) {
			ownershipFindings = append(ownershipFindings, BlockingFinding{
				Code:        FindingOwnershipViolation,
				Severity:    SeverityBlocking,
				Message:     sf.Message,
				Remediation: "revert out-of-scope or denied file changes, or update .bsq/spec.json",
			})
		}
	}
	staticFindings := ScanDiffAntiFalsification(diffU0)

	revertCheckEnabled := cfg.IsRevertCheck()
	if activeAcorn != nil && !activeAcorn.Manifest.Verify.EffectiveRevertCheck(activeAcorn.Manifest.ArtifactMode) {
		revertCheckEnabled = false
	}
	revertSummary, revertFindings, revertEvidence, err := RunRevertCheck(
		ctx,
		tmpWorktree,
		baseSHA,
		headSHA,
		changedFiles,
		contract,
		revertCheckEnabled,
		cfg.Timeout,
		opts.CheckRunner,
	)
	if err != nil {
		return CriticRunResult{}, err
	}

	checkResults, _ := RunChecks(ctx, contract.RequiredChecks, CheckRunOptions{
		Workdir: tmpWorktree,
		Timeout: cfg.Timeout,
		Runner:  opts.CheckRunner,
	})

	evidenceCmds := make([]EvidenceCommand, 0, len(checkResults)+len(revertEvidence))
	var checkFindings []BlockingFinding
	for _, r := range checkResults {
		evidenceCmds = append(evidenceCmds, EvidenceCommand{
			Command:    r.Command,
			ExitCode:   r.ExitCode,
			DurationMs: r.DurationMs,
			Summary:    r.Summary,
		})
		if !r.Passed {
			checkFindings = append(checkFindings, BlockingFinding{
				Code:        FindingCheckFailed,
				File:        "",
				Line:        0,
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
			Workdir:     tmpWorktree,
			OrgPackDir:  opts.OrgPackDir,
			Acorn:       acornName,
			Files:       changedFiles,
			ChangedOnly: len(changedFiles) > 0,
			Timeout:     cfg.Timeout,
			Getenv:      opts.Getenv,
			LookPath:    opts.LinterLookPath,
		}
		var linterRes LinterSuiteResult
		var linterErr error
		if opts.LinterRunner != nil {
			linterRes, linterErr = opts.LinterRunner(ctx, linterOpts)
		} else {
			linterRes, linterErr = RunLinters(ctx, linterOpts)
		}
		if linterErr != nil {
			return CriticRunResult{}, fmt.Errorf("layer 1 linters failed: %w", linterErr)
		}
		evidenceCmds = append(evidenceCmds, linterRes.Evidence...)
		linterBlocking = linterRes.BlockingFindings
		layer1Advisory = linterRes.AdvisoryFindings
	}

	layer1Findings := make([]BlockingFinding, 0, len(ownershipFindings)+len(staticFindings)+len(revertFindings)+len(checkFindings)+len(linterBlocking))
	layer1Findings = append(layer1Findings, ownershipFindings...)
	layer1Findings = append(layer1Findings, staticFindings...)
	layer1Findings = append(layer1Findings, revertFindings...)
	layer1Findings = append(layer1Findings, checkFindings...)
	layer1Findings = append(layer1Findings, linterBlocking...)

	antiFalsify := AntiFalsificationSummary{
		StaticViolations:    len(staticFindings),
		OwnershipViolations: len(ownershipFindings),
		RevertCheckRan:      revertSummary.RevertCheckRan,
		RevertCheckPassed:   revertSummary.RevertCheckPassed,
		RevertCheckOutcome:  revertSummary.RevertCheckOutcome,
	}

	customRubric, err := LoadCriticRubric(opts.Workdir, cfg.Rubric)
	if err != nil {
		return CriticRunResult{}, err
	}
	var acornRubric string
	var acornPersona string
	if activeAcorn != nil {
		acornRubric = activeAcorn.CriticRubric
		acornPersona = FormatAcornPersonaOverlay(activeAcorn, RoleCritic)
	}
	mergedRubric := MergeAcornCriticRubric(orgRubric, acornRubric, customRubric)
	prompt := BuildCriticPromptWithRubric(contract, diffText, antiFalsify, layer1Findings, evidenceCmds, mergedRubric)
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

	var verdict CriticVerdict
	if len(layer1Findings) > 0 {
		modelName := strings.TrimSpace(cfg.Model)
		if modelName == "" {
			modelName = cfg.Backend
		}
		verdict = CriticVerdict{
			Verdict:          VerdictFail,
			CriticModel:      modelName,
			EvidenceCommands: evidenceCmds,
			BlockingFindings: layer1Findings,
			AdvisoryFindings: layer1Advisory,
		}
	} else {
		schemaJSON := CriticVerdictJSONSchema()
		schemaFile, schemaErr := os.CreateTemp("", "flightdeck-critic-schema-*.json")
		if schemaErr != nil {
			return CriticRunResult{}, fmt.Errorf("create critic schema file: %w", schemaErr)
		}
		schemaPath := schemaFile.Name()
		defer func() { _ = os.Remove(schemaPath) }()
		if _, wErr := schemaFile.WriteString(schemaJSON); wErr != nil {
			_ = schemaFile.Close()
			return CriticRunResult{}, fmt.Errorf("write critic schema file: %w", wErr)
		}
		_ = schemaFile.Close()

		req := CriticLLMRequest{
			Workdir:           tmpWorktree,
			Config:            cfg,
			Contract:          contract,
			BaseSHA:           baseSHA,
			HeadSHA:           headSHA,
			DiffSHA:           diffSHA,
			DiffText:          diffText,
			Attempt:           attempt,
			Prompt:            prompt,
			SchemaJSON:        schemaJSON,
			SchemaPath:        schemaPath,
			AntiFalsification: antiFalsify,
			EvidenceCommands:  evidenceCmds,
		}

		llmCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()

		var llmErr error
		if opts.LLMRunner != nil {
			verdict, llmErr = opts.LLMRunner(llmCtx, req)
		} else {
			verdict, llmErr = invokeCriticSubprocess(llmCtx, req)
		}
		if llmErr != nil {
			return CriticRunResult{}, fmt.Errorf("layer 2 critic failed: %w", llmErr)
		}
		verdict = normalizeVerdictFindings(verdict)
		if len(layer1Advisory) > 0 {
			verdict.AdvisoryFindings = append(append([]AdvisoryFinding(nil), layer1Advisory...), verdict.AdvisoryFindings...)
		}
		verdict.EvidenceCommands = mergeEvidenceCommands(evidenceCmds, verdict.EvidenceCommands)
	}

	durMs := nowFn().Sub(startTime).Milliseconds()
	if durMs < 0 {
		durMs = 0
	}
	verdict.SchemaVersion = VerdictSchemaVersion
	verdict.TaskID = contract.TaskID
	verdict.Attempt = attempt
	verdict.DiffSHA = diffSHA
	verdict.BaseSHA = baseSHA
	verdict.HeadSHA = headSHA
	verdict.DurationMs = durMs
	verdict.AntiFalsification = &antiFalsify
	verdict.CreatedAt = nowFn().UTC()
	if strings.TrimSpace(verdict.CriticModel) == "" {
		if strings.TrimSpace(cfg.Model) != "" {
			verdict.CriticModel = cfg.Model
		} else {
			verdict.CriticModel = cfg.Backend
		}
	}
	if verdict.EvidenceCommands == nil {
		verdict.EvidenceCommands = []EvidenceCommand{}
	}
	if verdict.BlockingFindings == nil {
		verdict.BlockingFindings = []BlockingFinding{}
	}

	if err := WriteCriticVerdict(opts.Workdir, verdict); err != nil {
		return CriticRunResult{}, err
	}
	verdictPath := VerdictPath(opts.Workdir, contract.TaskID, attempt)

	pane := strings.TrimSpace(opts.Pane)
	if pane == "" {
		pane = "critic"
	}
	appendCriticLedgerEventBestEffort(opts.Workdir, opts.Getenv, ledger.EventCriticVerdict, opts.Session, pane, contract.TaskID, verdict)

	res := CriticRunResult{
		Verdict:         verdict,
		VerdictPath:     verdictPath,
		Prompt:          prompt,
		DetachedWorkdir: tmpWorktree,
	}

	if verdict.Verdict == VerdictFail && int64(attempt) >= cfg.MaxAttempts {
		res.Escalated = true
		res.EscalationCard = FormatCriticEscalationCard(contract, verdict, int(cfg.MaxAttempts), opts.PRNumber)
		appendCriticLedgerEventBestEffort(
			opts.Workdir,
			opts.Getenv,
			ledger.EventEscalationOpened,
			opts.Session,
			pane,
			contract.TaskID,
			map[string]any{
				"id":       fmt.Sprintf("%s-attempt-%d", contract.TaskID, attempt),
				"pane":     pane,
				"reason":   fmt.Sprintf("critic_3_strike: %s failed after %d/%d attempts", contract.TaskID, attempt, cfg.MaxAttempts),
				"trigger":  "critic_3_strike",
				"task_id":  contract.TaskID,
				"attempt":  attempt,
				"diff_sha": diffSHA,
			},
		)
	}

	return res, nil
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

// BuildCriticPrompt constructs the zero-context prompt containing ONLY the
// AcceptanceContract, 6-axis review rubric, git diff, Layer 1 anti-falsification
// summary/findings, and check evidence (never transcripts or board.jsonl).
func BuildCriticPrompt(
	contract AcceptanceContract,
	diffText string,
	antiFalsify AntiFalsificationSummary,
	layer1Findings []BlockingFinding,
	evidence []EvidenceCommand,
) string {
	return BuildCriticPromptWithRubric(contract, diffText, antiFalsify, layer1Findings, evidence, "")
}

// BuildCriticPromptWithRubric constructs the zero-context Critic prompt and
// appends an optional per-repo custom rubric when non-empty.
func BuildCriticPromptWithRubric(
	contract AcceptanceContract,
	diffText string,
	antiFalsify AntiFalsificationSummary,
	layer1Findings []BlockingFinding,
	evidence []EvidenceCommand,
	customRubric string,
) string {
	contractJSON, _ := json.MarshalIndent(contract, "", "  ")
	antiJSON, _ := json.MarshalIndent(antiFalsify, "", "  ")
	evidenceJSON, _ := json.MarshalIndent(evidence, "", "  ")

	var b strings.Builder
	b.WriteString("You are the FlightDeck Zero-Context Adversarial Critic.\n")
	b.WriteString("Evaluate the implementation strictly against the AcceptanceContract, 6-Axis Rubric, and git diff below.\n")
	b.WriteString("Verify positive and negative/error-path test coverage for every behavioural assertion, and flag mocked core invariants or swallowed errors (`_ = ...`).\n\n")

	b.WriteString(DefaultCriticRubricText)
	b.WriteString("\n\n")
	if lspHint := formatLSPAvailabilityHint(""); lspHint != "" {
		b.WriteString(lspHint)
		b.WriteString("\n\n")
	}

	if trimmedRubric := strings.TrimSpace(customRubric); trimmedRubric != "" {
		if strings.HasPrefix(trimmedRubric, OrgRubricHeading) || strings.HasPrefix(trimmedRubric, AcornRubricHeading) {
			b.WriteString(trimmedRubric)
		} else {
			b.WriteString(RepoRubricHeading + "\n")
			b.WriteString(trimmedRubric)
		}
		b.WriteString("\n\n")
	}

	if antiFalsify.RevertCheckOutcome == RevertOutcomeInconclusiveAPIAddition {
		b.WriteString("IMPORTANT (Amendment 1.5): The deterministic revert-check returned `inconclusive_api_addition` because reverting production files caused a compile error on newly added symbols. Explicitly audit assertion quality on all newly added symbols in the diff.\n\n")
	}

	b.WriteString("## AcceptanceContract\n```json\n")
	b.Write(contractJSON)
	b.WriteString("\n```\n\n")

	b.WriteString("## Layer 1 Anti-Falsification Summary\n```json\n")
	b.Write(antiJSON)
	b.WriteString("\n```\n\n")

	if len(layer1Findings) > 0 {
		findingsJSON, _ := json.MarshalIndent(layer1Findings, "", "  ")
		b.WriteString("## Layer 1 Findings\n```json\n")
		b.Write(findingsJSON)
		b.WriteString("\n```\n\n")
	}

	b.WriteString("## Required Check Evidence\n```json\n")
	b.Write(evidenceJSON)
	b.WriteString("\n```\n\n")

	b.WriteString("## Git Diff\n```diff\n")
	b.WriteString(diffText)
	b.WriteString("\n```\n")
	return b.String()
}

// FormatCriticEscalationCard formats the mandatory 4-line Escalation Card
// prefixed with `[escalate] critic-exhausted` when K attempts are exhausted.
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
		f := verdict.BlockingFindings[0]
		topFinding = fmt.Sprintf("%s: %s", f.Code, f.Message)
	}

	lines := []string{
		fmt.Sprintf("[escalate] critic-exhausted (%s, attempt %d/%d)", contract.TaskID, verdict.Attempt, maxAttempts),
		fmt.Sprintf("1. **Why this needs your approval:** `critic_3_strike` — task %q failed %d/%d critic attempts (%s)", contract.TaskID, verdict.Attempt, maxAttempts, topFinding),
		fmt.Sprintf("2. **Blast radius:** %s, diff_sha `%s`, %d blocking finding(s), owned_paths: %s", prLabel, verdict.DiffSHA, len(verdict.BlockingFindings), strings.Join(contract.OwnedPaths, ", ")),
		fmt.Sprintf("3. **Verification status:** %s", checkSummary),
		"4. **Decision needed & CTO recommendation:** Review blocking findings and either narrow scope/fix or override; CTO recommends inspecting latest verdict receipt before retrying.",
	}
	return strings.Join(lines, "\n")
}

func invokeCriticSubprocess(ctx context.Context, req CriticLLMRequest) (CriticVerdict, error) {
	var cmd *exec.Cmd
	switch strings.ToLower(strings.TrimSpace(req.Config.Backend)) {
	case "claude":
		cmd = BuildClaudeCriticCommand(ctx, req.Workdir, req.SchemaJSON, req.Prompt, req.Config)
	default:
		cmd = BuildAgyCriticCommand(ctx, req.Workdir, req.SchemaPath, req.Prompt, req.Config)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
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

	var direct CriticVerdict
	if err := json.Unmarshal(trimmed, &direct); err == nil && (direct.Verdict == VerdictPass || direct.Verdict == VerdictFail) {
		return normalizeVerdictFindings(direct), nil
	}

	var wrapper struct {
		StructuredOutput json.RawMessage `json:"structured_output"`
		Result           string          `json:"result"`
		Response         string          `json:"response"`
	}
	if err := json.Unmarshal(trimmed, &wrapper); err == nil {
		if len(wrapper.StructuredOutput) > 0 {
			var v CriticVerdict
			if uErr := json.Unmarshal(wrapper.StructuredOutput, &v); uErr == nil && (v.Verdict == VerdictPass || v.Verdict == VerdictFail) {
				return normalizeVerdictFindings(v), nil
			}
		}
		for _, candidate := range []string{wrapper.Result, wrapper.Response} {
			if c := strings.TrimSpace(candidate); c != "" {
				var v CriticVerdict
				if uErr := json.Unmarshal([]byte(c), &v); uErr == nil && (v.Verdict == VerdictPass || v.Verdict == VerdictFail) {
					return normalizeVerdictFindings(v), nil
				}
			}
		}
	}

	return CriticVerdict{}, fmt.Errorf("unable to parse critic verdict JSON from LLM output")
}

// normalizeVerdictFindings separates BLOCKING vs ADVISORY findings and enforces
// severity-based verdict gating: only BLOCKING findings fail the PR, while
// ADVISORY-only findings pass and are preserved in AdvisoryFindings.
func normalizeVerdictFindings(v CriticVerdict) CriticVerdict {
	var blocking []BlockingFinding
	advisory := append([]AdvisoryFinding(nil), v.AdvisoryFindings...)

	for _, f := range v.BlockingFindings {
		if strings.EqualFold(string(f.Severity), string(SeverityAdvisory)) {
			f.Severity = SeverityAdvisory
			advisory = append(advisory, f)
			continue
		}
		blocking = append(blocking, f)
	}
	for i := range advisory {
		if advisory[i].Severity == "" {
			advisory[i].Severity = SeverityAdvisory
		}
	}

	v.BlockingFindings = blocking
	v.AdvisoryFindings = advisory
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
		if _, ok := seen[ev.Command]; ok {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func appendCriticLedgerEventBestEffort(workdir string, getenv func(string) string, evType ledger.EventType, session, pane, taskID string, payload any) {
	if strings.TrimSpace(workdir) == "" {
		return
	}
	ledgerDir := ResolveLedgerDir(workdir)
	if info, err := os.Stat(ledgerDir); err != nil || !info.IsDir() {
		if strings.TrimSpace(session) == "" {
			return
		}
		if err := os.MkdirAll(ledgerDir, 0o755); err != nil {
			return
		}
	}
	fsyncPolicy := ledger.ParseFsyncPolicy(ResolveStringConfig("", workdir, EnvLedgerFsync, DefaultLedgerFsync, getenv))
	compactEvery := int(ResolveInt64Config(0, workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, getenv))
	store, _, err := ledger.Open(ledger.Options{
		Dir:          ledgerDir,
		Fsync:        fsyncPolicy,
		CompactEvery: compactEvery,
	})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		rawPayload = []byte("{}")
	}
	_, _ = store.Append(ledger.Envelope{
		Type:    evType,
		Session: session,
		Pane:    pane,
		TaskID:  taskID,
		Payload: rawPayload,
	})
}

func gitRevParse(ctx context.Context, workdir, ref string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", ref)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func gitDiffNameOnly(ctx context.Context, workdir, baseSHA, headSHA string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "diff", "--name-only", fmt.Sprintf("%s..%s", baseSHA, headSHA))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git diff --name-only: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	var files []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			files = append(files, trimmed)
		}
	}
	return files, nil
}

func gitDiffZeroContext(ctx context.Context, workdir, baseSHA, headSHA string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "diff", "-U0", fmt.Sprintf("%s..%s", baseSHA, headSHA))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git diff -U0: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func addDetachedWorktree(ctx context.Context, repoDir, tmpWorktree, headSHA string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "worktree", "add", "--detach", tmpWorktree, headSHA)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree add --detach %s %s: %w (%s)", tmpWorktree, headSHA, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func removeDetachedWorktree(repoDir, tmpWorktree string) error {
	cmd := exec.Command("git", "-C", repoDir, "worktree", "remove", "--force", tmpWorktree)
	err := cmd.Run()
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

// RecordCriticVerdictOptions configures recording a manual/CLI Critic verdict.
type RecordCriticVerdictOptions struct {
	Workdir string
	PR      int
	TaskID  string
	Verdict CriticVerdictStatus
	Bounces int
	Summary string
	Model   string
	DiffSHA string
	Session string
	Pane    string
	Getenv  func(string) string
	Now     func() time.Time
}

// RecordCriticVerdictResult summarises the persisted verdict(s).
type RecordCriticVerdictResult struct {
	TaskID       string          `json:"task_id"`
	Verdict      CriticVerdict   `json:"verdict"`
	VerdictPaths []string        `json:"verdict_paths"`
	Recorded     []CriticVerdict `json:"recorded"`
}

// RecordCriticVerdict validates, persists `.bsq/verdicts/` JSON receipt(s), and
// appends `CRITIC_VERDICT` ledger event(s). When Bounces > 0 and Verdict is PASS,
// it records Bounces prior FAIL attempt receipts so bounce/rejection metrics
// remain consistent with automated Critic runs.
func RecordCriticVerdict(opts RecordCriticVerdictOptions) (RecordCriticVerdictResult, error) {
	wd := strings.TrimSpace(opts.Workdir)
	if wd == "" {
		wd = "."
	}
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
		if shaOut, err := exec.Command("git", "-C", wd, "rev-parse", "HEAD").Output(); err == nil {
			cand := strings.ToLower(strings.TrimSpace(string(shaOut)))
			if diffSHARe.MatchString(cand) {
				diffSHA = cand
			}
		}
	}
	if !diffSHARe.MatchString(diffSHA) {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%d", taskID, verdict, now.UnixNano())))
		diffSHA = hex.EncodeToString(sum[:])
	}

	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = "manual"
	}
	summary := strings.TrimSpace(opts.Summary)
	if summary == "" {
		if verdict == VerdictPass {
			summary = "Recorded PASS verdict"
		} else {
			summary = "Recorded FAIL verdict"
		}
	}

	baseAttempt := 1
	if existing, err := ListCriticVerdicts(wd, taskID); err == nil && len(existing) > 0 {
		baseAttempt = existing[len(existing)-1].Attempt + 1
	}

	pane := strings.TrimSpace(opts.Pane)
	if pane == "" {
		pane = "critic"
	}

	var recorded []CriticVerdict
	var paths []string

	// Record prior bounce FAIL attempts if requested on a PASS verdict.
	if verdict == VerdictPass && opts.Bounces > 0 {
		for i := 0; i < opts.Bounces; i++ {
			attempt := baseAttempt + i
			failV := CriticVerdict{
				SchemaVersion:    VerdictSchemaVersion,
				TaskID:           taskID,
				Verdict:          VerdictFail,
				Attempt:          attempt,
				DiffSHA:          diffSHA,
				CriticModel:      model,
				EvidenceCommands: []EvidenceCommand{},
				BlockingFindings: []BlockingFinding{{
					Code:        FindingAssertionUnmet,
					Severity:    SeverityBlocking,
					File:        "",
					Line:        0,
					Message:     summary,
					Remediation: "Address critic bounce feedback",
				}},
				CreatedAt: now.Add(-time.Duration(opts.Bounces-i) * time.Second),
			}
			if err := WriteCriticVerdict(wd, failV); err != nil {
				return RecordCriticVerdictResult{}, err
			}
			appendCriticLedgerEventBestEffort(wd, opts.Getenv, ledger.EventCriticVerdict, opts.Session, pane, taskID, failV)
			recorded = append(recorded, failV)
			paths = append(paths, VerdictPath(wd, taskID, attempt))
		}
		baseAttempt += opts.Bounces
	}

	finalV := CriticVerdict{
		SchemaVersion:    VerdictSchemaVersion,
		TaskID:           taskID,
		Verdict:          verdict,
		Attempt:          baseAttempt,
		DiffSHA:          diffSHA,
		CriticModel:      model,
		EvidenceCommands: []EvidenceCommand{},
		BlockingFindings: []BlockingFinding{},
		CreatedAt:        now,
	}
	if verdict == VerdictFail {
		finalV.BlockingFindings = []BlockingFinding{{
			Code:        FindingAssertionUnmet,
			Severity:    SeverityBlocking,
			File:        "",
			Line:        0,
			Message:     summary,
			Remediation: "Address critic findings",
		}}
	} else if summary != "" {
		finalV.AdvisoryFindings = []AdvisoryFinding{{
			Code:        "RECORDED_SUMMARY",
			Severity:    SeverityAdvisory,
			File:        "",
			Line:        0,
			Message:     summary,
			Remediation: "None",
		}}
	}

	if err := WriteCriticVerdict(wd, finalV); err != nil {
		return RecordCriticVerdictResult{}, err
	}
	appendCriticLedgerEventBestEffort(wd, opts.Getenv, ledger.EventCriticVerdict, opts.Session, pane, taskID, finalV)
	recorded = append(recorded, finalV)
	paths = append(paths, VerdictPath(wd, taskID, baseAttempt))

	return RecordCriticVerdictResult{
		TaskID:       taskID,
		Verdict:      finalV,
		VerdictPaths: paths,
		Recorded:     recorded,
	}, nil
}

func loadOptionalCriticSpec(workdir, explicitPath string) (*spec.Spec, error) {
	path := strings.TrimSpace(explicitPath)
	explicit := path != ""
	if !explicit {
		candidate := filepath.Join(workdir, spec.DefaultRelPath)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			return nil, nil
		}
		path = candidate
	}
	s, err := spec.Load(path)
	if err != nil {
		return nil, err
	}
	rep := spec.Validate(s, spec.ValidateOptions{})
	if !rep.Valid {
		if explicit {
			return nil, fmt.Errorf("spec %s failed validation (%d blocking finding(s))", path, len(rep.Blocking))
		}
		return nil, nil
	}
	return s, nil
}
