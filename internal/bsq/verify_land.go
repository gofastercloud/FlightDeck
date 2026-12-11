package bsq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// PRChangedFile represents a file entry returned by `gh pr view --json files`.
type PRChangedFile struct {
	Path string `json:"path" yaml:"path"`
}

// PRMetadata holds the GitHub pull request fields inspected by `bsq verify-and-land`.
type PRMetadata struct {
	Number       int             `json:"number" yaml:"number"`
	Title        string          `json:"title" yaml:"title"`
	HeadRefName  string          `json:"headRefName" yaml:"head_ref_name"`
	HeadRefOid   string          `json:"headRefOid" yaml:"head_ref_oid"`
	BaseRefName  string          `json:"baseRefName" yaml:"base_ref_name"`
	State        string          `json:"state" yaml:"state"`
	URL          string          `json:"url" yaml:"url"`
	Files        []PRChangedFile `json:"files,omitempty" yaml:"files,omitempty"`
	ChangedFiles []string        `json:"changed_files,omitempty" yaml:"changed_files,omitempty"`
}

// EffectiveChangedFiles returns all changed file paths recorded on the PR metadata.
func (m PRMetadata) EffectiveChangedFiles() []string {
	seen := make(map[string]bool, len(m.ChangedFiles)+len(m.Files))
	var out []string
	for _, p := range m.ChangedFiles {
		trimmed := strings.TrimSpace(p)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	for _, f := range m.Files {
		trimmed := strings.TrimSpace(f.Path)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	return out
}

// BounceAttempt records a single Critic failure round during `verify-and-land`.
type BounceAttempt struct {
	Round         int               `json:"round" yaml:"round"`
	HeadSHA       string            `json:"head_sha" yaml:"head_sha"`
	BlockingCount int               `json:"blocking_count" yaml:"blocking_count"`
	Findings      []BlockingFinding `json:"findings,omitempty" yaml:"findings,omitempty"`
	VerdictPath   string            `json:"verdict_path,omitempty" yaml:"verdict_path,omitempty"`
}

// VerifyAndLandOptions configures RunVerifyAndLand.
type VerifyAndLandOptions struct {
	Workdir        string
	PRNumber       int
	TaskID         string
	MaxBounces     int
	MergePolicy    MergePolicy
	Format         string // "yaml" (default) or "json"
	DryRun         bool
	YOLO           bool
	Session        string
	ApprovedBy     string
	Contract       *AcceptanceContract
	VerifyCommands []string
	Getenv         func(string) string
	Now            func() time.Time
	ViewPR         func(ctx context.Context, workdir string, prNumber int) (PRMetadata, error)
	RunCritic      func(ctx context.Context, opts CriticRunOptions) (CriticRunResult, error)
	OnBounce       func(ctx context.Context, attempt BounceAttempt) (newHeadSHA string, err error)
	Git            MQGitRunner
	GH             MQGHRunner
	CheckRunner    func(ctx context.Context, commands []string, opts CheckRunOptions) ([]CheckRunResult, bool)
	CleanupOptions *PostMergeCleanupOptions
	VisualMode     string
	VisualCommand  string
	VisualURL      string
	VisualOutDir   string
	RunVisualGate  func(ctx context.Context, opts VisualGateOptions) (VisualGateResult, error)
}

// VerifyAndLandReceipt is the concise, deterministic outcome emitted by `bsq verify-and-land`.
type VerifyAndLandReceipt struct {
	PR              int                     `json:"pr" yaml:"pr"`
	HeadSHA         string                  `json:"head_sha" yaml:"head_sha"`
	Status          string                  `json:"status" yaml:"status"`
	Stage           string                  `json:"stage" yaml:"stage"`
	CriticVerdict   string                  `json:"critic_verdict,omitempty" yaml:"critic_verdict,omitempty"`
	Bounces         int                     `json:"bounces" yaml:"bounces"`
	BounceHistory   []BounceAttempt         `json:"bounce_history,omitempty" yaml:"bounce_history,omitempty"`
	Advisories      int                     `json:"advisories" yaml:"advisories"`
	MQStatus        string                  `json:"mq_status,omitempty" yaml:"mq_status,omitempty"`
	CIStatus        string                  `json:"ci_status,omitempty" yaml:"ci_status,omitempty"`
	Merged          bool                    `json:"merged" yaml:"merged"`
	EscalationCard  string                  `json:"escalation_card,omitempty" yaml:"escalation_card,omitempty"`
	Error           string                  `json:"error,omitempty" yaml:"error,omitempty"`
	Cleanup         *PostMergeCleanupResult `json:"cleanup,omitempty" yaml:"cleanup,omitempty"`
	Sweep           *SweepDeferredResult    `json:"sweep,omitempty" yaml:"sweep,omitempty"`
	ThresholdSweep  *ThresholdSweepResult   `json:"threshold_sweep,omitempty" yaml:"threshold_sweep,omitempty"`
	CleanupWarnings []string                `json:"cleanup_warnings,omitempty" yaml:"cleanup_warnings,omitempty"`
	VisualStatus    string                  `json:"visual_status,omitempty" yaml:"visual_status,omitempty"`
	VisualBlocking  []string                `json:"visual_blocking,omitempty" yaml:"visual_blocking,omitempty"`
	VisualAdvisories []string               `json:"visual_advisories,omitempty" yaml:"visual_advisories,omitempty"`
	VisualArtifacts []string                `json:"visual_artifacts,omitempty" yaml:"visual_artifacts,omitempty"`
	VisualSkipped   bool                    `json:"visual_skipped,omitempty" yaml:"visual_skipped,omitempty"`
	VisualSkipReason string                 `json:"visual_skip_reason,omitempty" yaml:"visual_skip_reason,omitempty"`
}

// DefaultViewPRMetadata inspects a GitHub pull request via `gh pr view`.
func DefaultViewPRMetadata(ctx context.Context, workdir string, prNumber int) (PRMetadata, error) {
	out, err := RunGHOutput(ctx, GHExecOptions{Workdir: workdir},
		"pr", "view", strconv.Itoa(prNumber),
		"--json", "number,title,headRefName,headRefOid,baseRefName,state,url,files",
	)
	if err != nil {
		return PRMetadata{}, fmt.Errorf("gh pr view #%d: %w", prNumber, err)
	}
	var meta PRMetadata
	if err := json.Unmarshal(out, &meta); err != nil {
		return PRMetadata{}, fmt.Errorf("parse gh pr view #%d output: %w", prNumber, err)
	}
	return meta, nil
}

type dryRunGHRunner struct {
	inner MQGHRunner
}

func (d dryRunGHRunner) CommentPR(context.Context, string, int, string) error {
	return nil
}

func (d dryRunGHRunner) CheckPR(ctx context.Context, workdir string, prNumber int) (MQGHChecksStatus, string, error) {
	return d.inner.CheckPR(ctx, workdir, prNumber)
}

func (d dryRunGHRunner) MergePR(context.Context, string, MQGHMergeOptions) error {
	return nil
}

// RunVerifyAndLand executes the bounded Critic bounce loop, enqueues passing PRs
// into the bisecting Merge Queue, verifies GitHub CI checks, and either lands
// with `--match-head-commit` (omitting `--delete-branch`) or emits a 4-line
// Escalation Card under `human-approval`.
func RunVerifyAndLand(ctx context.Context, opts VerifyAndLandOptions) (VerifyAndLandReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	receipt := VerifyAndLandReceipt{
		PR:     opts.PRNumber,
		Status: "failed",
		Stage:  "preflight",
	}
	if opts.PRNumber <= 0 {
		receipt.Error = fmt.Sprintf("invalid PR number %d: must be > 0", opts.PRNumber)
		return receipt, errors.New(receipt.Error)
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		workdir = "."
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	maxBounces := int(ResolveVerifyLandMaxBounces(int64(opts.MaxBounces), workdir, getenv))
	if maxBounces <= 0 {
		maxBounces = int(DefaultVerifyLandMaxBounces)
	}

	policyInput := strings.TrimSpace(string(opts.MergePolicy))
	if policyInput == "" {
		policyInput = LookupEnv(getenv, "BSQ_MERGE_POLICY")
	}
	mergePolicy, err := resolveMergePolicyFromValue(policyInput)
	if err != nil {
		receipt.Error = err.Error()
		return receipt, err
	}
	visualMode, err := ResolveVisualMode(opts.VisualMode)
	if err != nil {
		receipt.Error = err.Error()
		return receipt, err
	}
	yolo := opts.YOLO || ResolveYOLOEnv(getenv)
	if yolo {
		// Suppress non-safety-floor human-approval escalations in YOLO mode.
		mergePolicy = MergePolicyAuto
	}

	viewPR := opts.ViewPR
	if viewPR == nil {
		viewPR = DefaultViewPRMetadata
	}
	runCritic := opts.RunCritic
	if runCritic == nil {
		runCritic = RunCritic
	}
	ghRunner := opts.GH
	if ghRunner == nil {
		ghRunner = DefaultMQGHRunner{}
	}

	meta, err := viewPR(ctx, workdir, opts.PRNumber)
	if err != nil {
		receipt.Error = err.Error()
		return receipt, err
	}
	headSHA := strings.TrimSpace(meta.HeadRefOid)
	if headSHA == "" {
		receipt.Error = fmt.Sprintf("PR #%d has empty headRefOid", opts.PRNumber)
		return receipt, errors.New(receipt.Error)
	}
	receipt.HeadSHA = headSHA

	stateUpper := strings.ToUpper(strings.TrimSpace(meta.State))
	if stateUpper == "MERGED" || stateUpper == "CLOSED" {
		receipt.Error = fmt.Sprintf("PR #%d is %s and cannot be verified or landed", opts.PRNumber, stateUpper)
		return receipt, errors.New(receipt.Error)
	}

	branch := strings.TrimSpace(meta.HeadRefName)
	if branch == "" {
		branch = fmt.Sprintf("pr-%d", opts.PRNumber)
	}
	baseRef := strings.TrimSpace(meta.BaseRefName)
	if baseRef == "" {
		baseRef = "main"
	}
	taskID := strings.TrimSpace(opts.TaskID)
	if taskID == "" {
		taskID = fmt.Sprintf("pr-%d", opts.PRNumber)
	}

	// Stage 1: Bounded zero-context Critic bounce loop.
	receipt.Stage = "critic"
	var criticPassed bool
	for round := 1; round <= maxBounces; round++ {
		contract := opts.Contract
		if contract == nil {
			if loaded, loadErr := LoadAcceptanceContract(workdir, taskID); loadErr == nil {
				contract = &loaded
			} else if opts.RunCritic == nil {
				defaultContract := AcceptanceContract{
					SchemaVersion: ContractSchemaVersion,
					TaskID:        taskID,
					BaseRef:       baseRef,
					Goal:          fmt.Sprintf("Verify PR #%d meets acceptance criteria", opts.PRNumber),
					BehavioralAssertions: []BehavioralAssertion{
						{ID: "pr-scope", Description: fmt.Sprintf("Verify PR #%d meets acceptance criteria", opts.PRNumber)},
					},
				}
				contract = &defaultContract
			}
		}

		criticRes, criticErr := runCritic(ctx, CriticRunOptions{
			Workdir:  workdir,
			TaskID:   taskID,
			Contract: contract,
			BaseRef:  baseRef,
			HeadRef:  headSHA,
			Attempt:  round,
			PRNumber: opts.PRNumber,
			Session:  opts.Session,
			Getenv:   getenv,
			Now:      nowFn,
		})
		if criticErr != nil {
			receipt.Error = fmt.Sprintf("critic round %d failed: %v", round, criticErr)
			return receipt, errors.New(receipt.Error)
		}

		if criticRes.Verdict.Verdict == VerdictPass {
			receipt.CriticVerdict = string(VerdictPass)
			receipt.Advisories = len(criticRes.Verdict.AdvisoryFindings)
			criticPassed = true
			break
		}

		attempt := BounceAttempt{
			Round:         round,
			HeadSHA:       headSHA,
			BlockingCount: len(criticRes.Verdict.BlockingFindings),
			Findings:      criticRes.Verdict.BlockingFindings,
			VerdictPath:   criticRes.VerdictPath,
		}
		receipt.Bounces++
		receipt.BounceHistory = append(receipt.BounceHistory, attempt)
		receipt.CriticVerdict = string(VerdictFail)

		if round == maxBounces || opts.OnBounce == nil {
			receipt.Error = fmt.Sprintf("critic failed after %d/%d bounce(s) with %d blocking finding(s)", receipt.Bounces, maxBounces, attempt.BlockingCount)
			return receipt, errors.New(receipt.Error)
		}

		nextSHA, bounceErr := opts.OnBounce(ctx, attempt)
		if bounceErr != nil {
			receipt.Error = fmt.Sprintf("critic bounce %d handler failed: %v", round, bounceErr)
			return receipt, errors.New(receipt.Error)
		}
		nextSHA = strings.TrimSpace(nextSHA)
		if nextSHA == "" {
			// Re-inspect PR metadata to pick up pushed fix commit if handler didn't return SHA.
			if refreshed, refErr := viewPR(ctx, workdir, opts.PRNumber); refErr == nil {
				nextSHA = strings.TrimSpace(refreshed.HeadRefOid)
			}
		}
		if nextSHA == "" || nextSHA == headSHA {
			receipt.Error = fmt.Sprintf("critic bounce %d produced no new head SHA (still %s)", round, headSHA)
			return receipt, errors.New(receipt.Error)
		}
		headSHA = nextSHA
		receipt.HeadSHA = headSHA
	}

	if !criticPassed {
		receipt.Error = fmt.Sprintf("critic failed after %d bounce(s)", maxBounces)
		return receipt, errors.New(receipt.Error)
	}

	// Stage 1.5: Visual-Reviewer UI-PR gate (auto-triggered on UI globs or --visual=on).
	changedFiles := meta.EffectiveChangedFiles()
	uiFiles := DetectUIFiles(changedFiles)
	if visualMode == "on" || (visualMode == "auto" && len(uiFiles) > 0) {
		receipt.Stage = "visual"
		runVisual := opts.RunVisualGate
		if runVisual == nil {
			runVisual = DefaultRunVisualGate
		}
		vRes, vErr := runVisual(ctx, VisualGateOptions{
			Workdir:       workdir,
			PRNumber:      opts.PRNumber,
			ChangedFiles:  changedFiles,
			VisualMode:    visualMode,
			VisualCommand: opts.VisualCommand,
			VisualURL:     opts.VisualURL,
			VisualOutDir:  opts.VisualOutDir,
			Getenv:        getenv,
		})
		if vErr != nil {
			receipt.VisualStatus = "failed"
			receipt.Error = fmt.Sprintf("visual-reviewer gate error: %v", vErr)
			return receipt, errors.New(receipt.Error)
		}
		receipt.VisualStatus = vRes.Status
		receipt.VisualArtifacts = append(receipt.VisualArtifacts, vRes.Artifacts...)
		receipt.VisualSkipped = vRes.Skipped
		receipt.VisualSkipReason = vRes.SkipReason
		for _, adv := range vRes.Advisories {
			receipt.VisualAdvisories = append(receipt.VisualAdvisories, fmt.Sprintf("%s:%d: [%s] %s", adv.File, adv.Line, adv.Rule, adv.Message))
		}
		for _, blk := range vRes.Blocking {
			receipt.VisualBlocking = append(receipt.VisualBlocking, fmt.Sprintf("%s:%d: [%s] %s", blk.File, blk.Line, blk.Rule, blk.Message))
		}
		if !vRes.Passed || len(vRes.Blocking) > 0 {
			receipt.Status = "failed"
			receipt.VisualStatus = "failed"
			receipt.Error = fmt.Sprintf("visual-reviewer gate failed with %d blocking finding(s)", len(vRes.Blocking))
			return receipt, errors.New(receipt.Error)
		}
	}

	// Stage 2: Enqueue into bisecting Merge Queue.
	receipt.Stage = "mq"
	if _, err := EnqueueMQ(ctx, MQEnqueueOptions{
		Workdir:         workdir,
		PRNumber:        opts.PRNumber,
		TaskID:          taskID,
		Branch:          branch,
		HeadSHA:         headSHA,
		BaseRef:         baseRef,
		NeedsHumanAppr:  mergePolicy == MergePolicyHumanApproval,
		SkipCriticCheck: true,
		Session:         opts.Session,
		Now:             nowFn,
		Getenv:          getenv,
	}); err != nil {
		receipt.MQStatus = "enqueue_failed"
		receipt.Error = fmt.Sprintf("mq enqueue failed: %v", err)
		return receipt, errors.New(receipt.Error)
	}

	// Stage 3: Verify GitHub CI checks are green before landing.
	receipt.Stage = "ci"
	ciStatus, ciSummary, ciErr := ghRunner.CheckPR(ctx, workdir, opts.PRNumber)
	if ciErr != nil {
		receipt.CIStatus = "ERROR"
		receipt.Error = fmt.Sprintf("gh pr checks failed: %v", ciErr)
		_, _ = EjectMQ(workdir, opts.PRNumber, receipt.Error, nil)
		return receipt, errors.New(receipt.Error)
	}
	receipt.CIStatus = string(ciStatus)
	if ciStatus != MQGHChecksPassed {
		receipt.Error = fmt.Sprintf("CI checks not green (%s): %s", ciStatus, strings.TrimSpace(ciSummary))
		_, _ = EjectMQ(workdir, opts.PRNumber, receipt.Error, nil)
		return receipt, errors.New(receipt.Error)
	}

	// Stage 4: Respect MergePolicy.
	if mergePolicy == MergePolicyHumanApproval {
		receipt.Stage = "merge"
		receipt.Status = "awaiting_human_approval"
		receipt.MQStatus = "parked_human_approval"
		receipt.Merged = false
		receipt.EscalationCard = formatVerifyLandEscalationCard(opts.PRNumber, branch, baseRef, headSHA, receipt.Advisories)
		return receipt, nil
	}

	receipt.Stage = "mq"
	effectiveGH := ghRunner
	if opts.DryRun {
		effectiveGH = dryRunGHRunner{inner: ghRunner}
	}

	mqRes, mqErr := RunMQ(ctx, MQRunOptions{
		Workdir: workdir,
		Config: MQConfig{
			MergePolicy: mergePolicy,
			MergeMethod: DefaultMQMergeMethod,
			BaseBranch:  baseRef,
		},
		Once:            true,
		SkipCriticCheck: true,
		YOLO:            yolo,
		VerifyCommands:  opts.VerifyCommands,
		Session:         opts.Session,
		ApprovedBy:      opts.ApprovedBy,
		Git:             opts.Git,
		GH:              effectiveGH,
		CheckRunner:     opts.CheckRunner,
		Getenv:          getenv,
		Now:             nowFn,
	})
	if mqErr != nil {
		receipt.MQStatus = "failed"
		receipt.Error = mqErr.Error()
		return receipt, mqErr
	}
	if len(mqRes.Ejected) > 0 {
		receipt.MQStatus = "ejected"
		receipt.Error = fmt.Sprintf("PR #%d ejected from merge queue: %s", opts.PRNumber, mqRes.Ejected[0].EjectReason)
		return receipt, errors.New(receipt.Error)
	}

	receipt.Stage = "complete"
	if opts.DryRun {
		receipt.Status = "dry_run"
		receipt.MQStatus = "verified"
		receipt.Merged = false
		return receipt, nil
	}

	receipt.Status = "merged"
	receipt.MQStatus = "merged"
	receipt.Merged = true
	runPostMergeCleanupAfterLand(ctx, opts, workdir, branch, baseRef, taskID, getenv, nowFn, &receipt)
	return receipt, nil
}

func runPostMergeCleanupAfterLand(
	ctx context.Context,
	opts VerifyAndLandOptions,
	workdir, branch, baseRef, taskID string,
	getenv func(string) string,
	nowFn func() time.Time,
	receipt *VerifyAndLandReceipt,
) {
	var cleanupOpts PostMergeCleanupOptions
	if opts.CleanupOptions != nil {
		cleanupOpts = *opts.CleanupOptions
	}
	if strings.TrimSpace(cleanupOpts.Workdir) == "" {
		cleanupOpts.Workdir = workdir
	}
	if strings.TrimSpace(cleanupOpts.Branch) == "" {
		cleanupOpts.Branch = branch
	}
	if strings.TrimSpace(cleanupOpts.DefaultBranch) == "" {
		cleanupOpts.DefaultBranch = baseRef
	}
	if cleanupOpts.PRNumber == 0 {
		cleanupOpts.PRNumber = opts.PRNumber
	}
	if strings.TrimSpace(cleanupOpts.TaskID) == "" {
		cleanupOpts.TaskID = taskID
	}
	if strings.TrimSpace(cleanupOpts.Session) == "" {
		cleanupOpts.Session = opts.Session
	}
	if cleanupOpts.Getenv == nil {
		cleanupOpts.Getenv = getenv
	}
	if cleanupOpts.Now == nil {
		cleanupOpts.Now = nowFn
	}

	cleanupRes, cleanupErr := CleanupMergedBranch(ctx, cleanupOpts)
	if cleanupErr != nil {
		receipt.CleanupWarnings = append(receipt.CleanupWarnings, fmt.Sprintf("post-merge cleanup: %v", cleanupErr))
	}
	if cleanupErr == nil || cleanupRes.Branch != "" {
		receipt.Cleanup = &cleanupRes
	}

	sweepRes, sweepErr := SweepDeferredCleanups(ctx, cleanupOpts)
	if sweepErr != nil {
		receipt.CleanupWarnings = append(receipt.CleanupWarnings, fmt.Sprintf("deferred cleanup sweep: %v", sweepErr))
	} else {
		receipt.Sweep = &sweepRes
	}

	threshRes, threshErr := EvaluateAndSweepThreshold(ctx, cleanupOpts)
	if threshErr != nil {
		receipt.CleanupWarnings = append(receipt.CleanupWarnings, fmt.Sprintf("threshold cleanup sweep: %v", threshErr))
	} else {
		receipt.ThresholdSweep = &threshRes
	}
}

func resolveMergePolicyFromValue(raw string) (MergePolicy, error) {
	if strings.TrimSpace(raw) == "" {
		return MergePolicyAuto, nil
	}
	switch MergePolicy(strings.ToLower(strings.TrimSpace(raw))) {
	case MergePolicyAuto:
		return MergePolicyAuto, nil
	case MergePolicyCIGreen:
		return MergePolicyCIGreen, nil
	case MergePolicyHumanApproval:
		return MergePolicyHumanApproval, nil
	default:
		return "", fmt.Errorf("invalid merge policy %q (must be %q, %q, or %q)", raw, MergePolicyAuto, MergePolicyCIGreen, MergePolicyHumanApproval)
	}
}

func formatVerifyLandEscalationCard(prNumber int, branch, baseRef, headSHA string, advisories int) string {
	shortSHA := headSHA
	if len(shortSHA) > 7 {
		shortSHA = shortSHA[:7]
	}
	return fmt.Sprintf(
		"1. Why this needs your approval: merge-policy: human-approval\n"+
			"2. Blast radius: PR #%d (%s -> %s, head %s)\n"+
			"3. Verification status: Critic PASS (%d advisories), MQ PASS, CI PASSED\n"+
			"4. Decision needed & CTO recommendation: Approve merge of PR #%d (CTO recommends merge)",
		prNumber, branch, baseRef, shortSHA, advisories, prNumber,
	)
}

// FormatVerifyAndLandReceipt formats a VerifyAndLandReceipt as YAML (default) or JSON.
func FormatVerifyAndLandReceipt(r VerifyAndLandReceipt, format string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "yaml":
		var b strings.Builder
		fmt.Fprintf(&b, "pr: %d\n", r.PR)
		fmt.Fprintf(&b, "head_sha: %s\n", yamlScalar(r.HeadSHA))
		fmt.Fprintf(&b, "status: %s\n", yamlScalar(r.Status))
		fmt.Fprintf(&b, "stage: %s\n", yamlScalar(r.Stage))
		if r.CriticVerdict != "" {
			fmt.Fprintf(&b, "critic_verdict: %s\n", yamlScalar(r.CriticVerdict))
		}
		fmt.Fprintf(&b, "bounces: %d\n", r.Bounces)
		fmt.Fprintf(&b, "advisories: %d\n", r.Advisories)
		if r.MQStatus != "" {
			fmt.Fprintf(&b, "mq_status: %s\n", yamlScalar(r.MQStatus))
		}
		if r.CIStatus != "" {
			fmt.Fprintf(&b, "ci_status: %s\n", yamlScalar(r.CIStatus))
		}
		fmt.Fprintf(&b, "merged: %t\n", r.Merged)
		if r.EscalationCard != "" {
			b.WriteString("escalation_card: |\n")
			for _, line := range strings.Split(strings.TrimRight(r.EscalationCard, "\n"), "\n") {
				b.WriteString("  " + line + "\n")
			}
		}
		if r.Error != "" {
			fmt.Fprintf(&b, "error: %s\n", yamlScalar(r.Error))
		}
		if r.Cleanup != nil {
			fmt.Fprintf(&b, "cleanup_deferred: %t\n", r.Cleanup.Deferred)
			if r.Cleanup.DeferReason != "" {
				fmt.Fprintf(&b, "cleanup_defer_reason: %s\n", yamlScalar(r.Cleanup.DeferReason))
			}
		}
		if r.Sweep != nil {
			fmt.Fprintf(&b, "sweep_cleaned: %d\n", r.Sweep.Cleaned)
		}
		if r.ThresholdSweep != nil && r.ThresholdSweep.Exceeded {
			fmt.Fprintf(&b, "threshold_exceeded: %t\n", r.ThresholdSweep.Exceeded)
		}
		if len(r.CleanupWarnings) > 0 {
			b.WriteString("cleanup_warnings:\n")
			for _, w := range r.CleanupWarnings {
				fmt.Fprintf(&b, "  - %s\n", yamlScalar(w))
			}
		}
		if r.VisualStatus != "" {
			fmt.Fprintf(&b, "visual_status: %s\n", yamlScalar(r.VisualStatus))
		}
		if r.VisualSkipped {
			fmt.Fprintf(&b, "visual_skipped: %t\n", r.VisualSkipped)
		}
		if r.VisualSkipReason != "" {
			fmt.Fprintf(&b, "visual_skip_reason: %s\n", yamlScalar(r.VisualSkipReason))
		}
		if len(r.VisualBlocking) > 0 {
			b.WriteString("visual_blocking:\n")
			for _, f := range r.VisualBlocking {
				fmt.Fprintf(&b, "  - %s\n", yamlScalar(f))
			}
		}
		if len(r.VisualAdvisories) > 0 {
			b.WriteString("visual_advisories:\n")
			for _, f := range r.VisualAdvisories {
				fmt.Fprintf(&b, "  - %s\n", yamlScalar(f))
			}
		}
		if len(r.VisualArtifacts) > 0 {
			b.WriteString("visual_artifacts:\n")
			for _, a := range r.VisualArtifacts {
				fmt.Fprintf(&b, "  - %s\n", yamlScalar(a))
			}
		}
		return b.String(), nil
	case "json":
		raw, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return "", err
		}
		return string(raw) + "\n", nil
	default:
		return "", fmt.Errorf("unsupported format %q (must be yaml or json)", format)
	}
}

func yamlScalar(s string) string {
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, ":\n\"'#") || strings.TrimSpace(s) != s {
		return strconv.Quote(s)
	}
	return s
}
