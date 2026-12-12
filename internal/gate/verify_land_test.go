package gate

import (
	"context"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/session"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeVerifyLandGit struct{}

func (fakeVerifyLandGit) RevParse(_ context.Context, _, _ string) (string, error) {
	return "base1111", nil
}

func (fakeVerifyLandGit) FetchAndRevParse(_ context.Context, _, _ string) (string, error) {
	return "base1111", nil
}

func (fakeVerifyLandGit) MergeTree(_ context.Context, _, _, _ string) (MergeTreeResult, error) {
	return MergeTreeResult{Clean: true, TreeOID: "tree9999"}, nil
}

func (fakeVerifyLandGit) CommitTree(_ context.Context, _, _ string, _ []string, _ string) (string, error) {
	return "commit8888", nil
}

func (fakeVerifyLandGit) UpdateRef(_ context.Context, _, _, _ string) error { return nil }
func (fakeVerifyLandGit) DeleteRef(_, _ string) error                       { return nil }
func (fakeVerifyLandGit) AddWorktree(_ context.Context, _, _, _ string) error {
	return nil
}
func (fakeVerifyLandGit) RemoveWorktree(_, _ string) error { return nil }
func (fakeVerifyLandGit) DiffSHA(_ context.Context, _, _, _ string) (string, error) {
	return "diff1111", nil
}
func (fakeVerifyLandGit) LogMessages(_ context.Context, _, _ string) (string, error) {
	return "feat: verify and land", nil
}

type fakeVerifyLandGH struct {
	ciStatus   MQGHChecksStatus
	ciSummary  string
	comments   []string
	mergeCalls []MQGHMergeOptions
}

func (f *fakeVerifyLandGH) CommentPR(_ context.Context, _ string, _ int, body string) error {
	f.comments = append(f.comments, body)
	return nil
}

func (f *fakeVerifyLandGH) CheckPR(_ context.Context, _ string, _ int) (MQGHChecksStatus, string, error) {
	return f.ciStatus, f.ciSummary, nil
}

func (f *fakeVerifyLandGH) MergePR(_ context.Context, _ string, opts MQGHMergeOptions) error {
	f.mergeCalls = append(f.mergeCalls, opts)
	return nil
}

func TestVerifyAndLand_HappyPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}

	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:  dir,
		PRNumber: 106,
		Getenv:   func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				Title:       "feat: verify-and-land",
				HeadRefName: "feat/verify-land",
				HeadRefOid:  "deadbeef1234",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			return CriticRunResult{
				Verdict: CriticVerdict{
					Verdict: VerdictPass,
					HeadSHA: opts.HeadRef,
					AdvisoryFindings: []AdvisoryFinding{
						{Severity: SeverityAdvisory, Message: "minor doc note"},
					},
				},
			}, nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
		CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
			return []CheckRunResult{{Command: "go test ./...", Passed: true}}, true
		},
	})
	if err != nil {
		t.Fatalf("RunVerifyAndLand failed: %v", err)
	}
	if receipt.Status != "merged" || !receipt.Merged || receipt.Stage != "complete" {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	if receipt.CriticVerdict != "PASS" || receipt.Advisories != 1 || receipt.CIStatus != "PASSED" {
		t.Fatalf("unexpected critic/CI fields: %+v", receipt)
	}
	if len(ghFake.comments) != 1 || ghFake.comments[0] != "Approved by CTO" {
		t.Fatalf("expected Approved by CTO comment, got %v", ghFake.comments)
	}
	if len(ghFake.mergeCalls) != 1 {
		t.Fatalf("expected 1 merge call, got %d", len(ghFake.mergeCalls))
	}
	args := strings.Join(BuildGHMergeArgs(ghFake.mergeCalls[0]), " ")
	if !strings.Contains(args, "--squash") || !strings.Contains(args, "--match-head-commit deadbeef1234") {
		t.Fatalf("unexpected merge args: %s", args)
	}
	if strings.Contains(args, "--delete-branch") {
		t.Fatalf("merge args must omit --delete-branch: %s", args)
	}
}

func TestVerifyAndLand_CriticBounceThenPass(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
	round := 0

	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:  dir,
		PRNumber: 106,
		Getenv:   func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				HeadRefName: "feat/verify-land",
				HeadRefOid:  "sha-round-1",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			round++
			if round == 1 {
				return CriticRunResult{
					Verdict: CriticVerdict{
						Verdict: VerdictFail,
						HeadSHA: opts.HeadRef,
						BlockingFindings: []BlockingFinding{
							{Severity: SeverityBlocking, Message: "missing nil check"},
						},
					},
				}, nil
			}
			return CriticRunResult{
				Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef},
			}, nil
		},
		OnBounce: func(_ context.Context, attempt BounceAttempt) (string, error) {
			if attempt.Round != 1 || attempt.BlockingCount != 1 {
				t.Fatalf("unexpected bounce attempt: %+v", attempt)
			}
			return "sha-round-2", nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
		CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
			return nil, true
		},
	})
	if err != nil {
		t.Fatalf("RunVerifyAndLand failed: %v", err)
	}
	if receipt.Bounces != 1 || receipt.HeadSHA != "sha-round-2" || !receipt.Merged {
		t.Fatalf("unexpected bounce-then-pass receipt: %+v", receipt)
	}
}

func TestVerifyAndLand_MaxBouncesAbort(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
	shas := []string{"sha-1", "sha-2", "sha-3"}
	idx := 0

	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:    dir,
		PRNumber:   106,
		MaxBounces: 2,
		Getenv:     func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				HeadRefName: "feat/verify-land",
				HeadRefOid:  shas[0],
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			return CriticRunResult{
				Verdict: CriticVerdict{
					Verdict: VerdictFail,
					HeadSHA: opts.HeadRef,
					BlockingFindings: []BlockingFinding{
						{Severity: SeverityBlocking, Message: "still broken"},
					},
				},
			}, nil
		},
		OnBounce: func(_ context.Context, _ BounceAttempt) (string, error) {
			idx++
			return shas[idx], nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
	})
	if err == nil {
		t.Fatal("expected max-bounces failure, got nil")
	}
	if receipt.Status != "failed" || receipt.Stage != "critic" || receipt.Bounces != 2 || receipt.Merged {
		t.Fatalf("unexpected max-bounces receipt: %+v", receipt)
	}
	if len(ghFake.mergeCalls) != 0 || len(ghFake.comments) != 0 {
		t.Fatalf("must not comment or merge on critic failure")
	}
}

func TestVerifyAndLand_CIFailureAbort(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksFailed, ciSummary: "unit-tests failed"}

	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:  dir,
		PRNumber: 106,
		Getenv:   func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				HeadRefName: "feat/verify-land",
				HeadRefOid:  "deadbeef",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			return CriticRunResult{Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef}}, nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
	})
	if err == nil {
		t.Fatal("expected CI failure error, got nil")
	}
	if receipt.Status != "failed" || receipt.Stage != "ci" || receipt.CIStatus != "FAILED" || receipt.Merged {
		t.Fatalf("unexpected CI failure receipt: %+v", receipt)
	}
	if len(ghFake.mergeCalls) != 0 {
		t.Fatalf("must not merge on CI failure")
	}
}

func TestVerifyAndLand_HumanApprovalEscalationCard(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}

	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:     dir,
		PRNumber:    106,
		MergePolicy: bsq.MergePolicyHumanApproval,
		Getenv:      func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				HeadRefName: "feat/verify-land",
				HeadRefOid:  "abcdef123456",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			return CriticRunResult{Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef}}, nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
	})
	if err != nil {
		t.Fatalf("RunVerifyAndLand failed: %v", err)
	}
	if receipt.Status != "awaiting_human_approval" || receipt.Merged {
		t.Fatalf("unexpected human-approval receipt: %+v", receipt)
	}
	for _, want := range []string{"1. Why this needs your approval", "2. Blast radius", "3. Verification status", "4. Decision needed & CTO recommendation"} {
		if !strings.Contains(receipt.EscalationCard, want) {
			t.Fatalf("escalation card missing %q:\n%s", want, receipt.EscalationCard)
		}
	}
	if len(ghFake.mergeCalls) != 0 || len(ghFake.comments) != 0 {
		t.Fatalf("human-approval must not comment or merge")
	}
}

func TestVerifyAndLand_DryRunAndReceiptFormats(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}

	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:  dir,
		PRNumber: 106,
		DryRun:   true,
		Getenv:   func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				HeadRefName: "feat/verify-land",
				HeadRefOid:  "deadbeef",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			return CriticRunResult{Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef}}, nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
		CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
			return nil, true
		},
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if receipt.Status != "dry_run" || receipt.Merged || receipt.MQStatus != "verified" {
		t.Fatalf("unexpected dry-run receipt: %+v", receipt)
	}
	if len(ghFake.comments) != 0 || len(ghFake.mergeCalls) != 0 {
		t.Fatalf("dry-run must not post comments or merge")
	}

	yamlOut, err := FormatVerifyAndLandReceipt(receipt, "yaml")
	if err != nil {
		t.Fatalf("FormatVerifyAndLandReceipt yaml: %v", err)
	}
	if !strings.Contains(yamlOut, "pr: 106") || !strings.Contains(yamlOut, "status: dry_run") {
		t.Fatalf("unexpected yaml output:\n%s", yamlOut)
	}

	jsonOut, err := FormatVerifyAndLandReceipt(receipt, "json")
	if err != nil {
		t.Fatalf("FormatVerifyAndLandReceipt json: %v", err)
	}
	var parsed VerifyAndLandReceipt
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("unmarshal json receipt: %v", err)
	}
	if parsed.PR != 106 || parsed.Status != "dry_run" {
		t.Fatalf("unexpected parsed json receipt: %+v", parsed)
	}
}

func TestRunVerifyAndLand_YOLOSuppressesHumanApprovalEscalation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:     dir,
		PRNumber:    115,
		MergePolicy: bsq.MergePolicyHumanApproval,
		YOLO:        true,
		Getenv:      func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				HeadRefName: "feat/yolo-land",
				HeadRefOid:  "deadbeef",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			return CriticRunResult{Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef}}, nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
		CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
			return nil, true
		},
	})
	if err != nil {
		t.Fatalf("RunVerifyAndLand YOLO failed: %v", err)
	}
	if !receipt.Merged || receipt.Status != "merged" || receipt.EscalationCard != "" {
		t.Fatalf("expected YOLO to suppress escalation card and merge, got %+v", receipt)
	}
}

func TestRunVerifyAndLand_PropagatesApprovedByTrailer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:     dir,
		PRNumber:    116,
		MergePolicy: bsq.MergePolicyAuto,
		ApprovedBy:  "Alice <alice@acme.io>",
		Getenv:      func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				HeadRefName: "feat/approved-by",
				HeadRefOid:  "deadbeef",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			return CriticRunResult{Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef}}, nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
		CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
			return nil, true
		},
	})
	if err != nil {
		t.Fatalf("RunVerifyAndLand failed: %v", err)
	}
	if !receipt.Merged || len(ghFake.mergeCalls) != 1 || ghFake.mergeCalls[0].ApprovedBy != "Alice <alice@acme.io>" {
		t.Fatalf("expected ApprovedBy propagated to MergePR, got %+v", ghFake.mergeCalls)
	}
}

func TestDefaultViewPRMetadataIgnoresStderrHints(t *testing.T) {
	binDir := t.TempDir()
	ghScript := filepath.Join(binDir, "gh")
	body := `#!/bin/sh
echo "hint: some stderr warning from gh" >&2
echo '{"number":204,"title":"Test PR","headRefName":"feat/test","headRefOid":"abc123","baseRefName":"main","state":"OPEN","url":"https://github.com/org/repo/pull/204"}'
`
	if err := os.WriteFile(ghScript, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("FLIGHTDECK_GH_APP_ID", "")
	t.Setenv("BSQ_GH_APP_ID", "")

	meta, err := DefaultViewPRMetadata(context.Background(), t.TempDir(), 204)
	if err != nil {
		t.Fatalf("DefaultViewPRMetadata failed: %v", err)
	}
	if meta.Number != 204 || meta.HeadRefOid != "abc123" || meta.HeadRefName != "feat/test" {
		t.Fatalf("unexpected PR metadata: %+v", meta)
	}
}

func TestRunVerifyAndLand_PostMergeCleanupAndThresholdSweep(t *testing.T) {
	t.Parallel()
	repoDir := initCleanupTestGitRepo(t)
	ledgerDir := filepath.Join(t.TempDir(), "ledger")
	wtClean := filepath.Join(t.TempDir(), "wt-vl-clean")
	wtExtra := filepath.Join(t.TempDir(), "wt-vl-extra")
	addSquashMergedWorktree(t, repoDir, "feat/vl-clean", wtClean)
	addSquashMergedWorktree(t, repoDir, "feat/vl-extra", wtExtra)
	runGitTest(t, repoDir, "merge", "--no-ff", "feat/vl-extra", "-m", "merge extra")

	ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
	var remoteDeleted []string
	getenv := func(k string) string {
		if k == session.EnvCleanupThreshold {
			return "2"
		}
		return ""
	}

	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:  repoDir,
		PRNumber: 310,
		Getenv:   getenv,
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				Title:       "feat: cleanup wiring",
				HeadRefName: "feat/vl-clean",
				HeadRefOid:  "deadbeef3100",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
		RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
			return CriticRunResult{
				Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef},
			}, nil
		},
		Git: fakeVerifyLandGit{},
		GH:  ghFake,
		CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
			return []CheckRunResult{{Command: "go test ./...", Passed: true}}, true
		},
		CleanupOptions: &session.PostMergeCleanupOptions{
			LedgerDir: ledgerDir,
			Owner:     "org",
			Repo:      "repo",
			DeleteRemoteBranchFn: func(_ context.Context, owner, repo, branch string) (gh.RemoteBranchDeleteResult, error) {
				remoteDeleted = append(remoteDeleted, branch)
				return gh.RemoteBranchDeleteResult{Owner: owner, Repo: repo, Branch: branch, Deleted: true}, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("RunVerifyAndLand failed: %v", err)
	}
	if !receipt.Merged || receipt.Status != "merged" {
		t.Fatalf("expected merged receipt, got %+v", receipt)
	}
	if len(receipt.CleanupWarnings) != 0 {
		t.Fatalf("unexpected cleanup warnings: %v", receipt.CleanupWarnings)
	}
	if receipt.Cleanup == nil || !receipt.Cleanup.RemoteDeleted || !receipt.Cleanup.WorktreeRemoved || !receipt.Cleanup.LocalBranchDeleted {
		t.Fatalf("expected full post-merge cleanup, got %+v", receipt.Cleanup)
	}
	if len(remoteDeleted) != 1 || remoteDeleted[0] != "feat/vl-clean" {
		t.Fatalf("unexpected remoteDeleted: %v", remoteDeleted)
	}
	if receipt.ThresholdSweep == nil || !receipt.ThresholdSweep.Exceeded {
		t.Fatalf("expected threshold sweep to trigger, got %+v", receipt.ThresholdSweep)
	}
	if _, err := os.Stat(wtClean); !os.IsNotExist(err) {
		t.Fatalf("expected wtClean to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(wtExtra); !os.IsNotExist(err) {
		t.Fatalf("expected wtExtra to be removed by threshold sweep, stat err=%v", err)
	}
}

func TestRunVerifyAndLand_DirtyWorktreeDeferredAndSwept(t *testing.T) {
	t.Parallel()
	repoDir := initCleanupTestGitRepo(t)
	ledgerDir := filepath.Join(t.TempDir(), "ledger")
	wtDirty := filepath.Join(t.TempDir(), "wt-vl-dirty")
	wtClean2 := filepath.Join(t.TempDir(), "wt-vl-clean2")
	addSquashMergedWorktree(t, repoDir, "feat/vl-dirty", wtDirty)
	addSquashMergedWorktree(t, repoDir, "feat/vl-clean2", wtClean2)

	untracked := filepath.Join(wtDirty, "uncommitted.txt")
	if err := os.WriteFile(untracked, []byte("dirty\n"), 0o644); err != nil {
		t.Fatalf("write dirty file: %v", err)
	}

	runLand := func(pr int, branch, sha string) VerifyAndLandReceipt {
		t.Helper()
		ghFake := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
		receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
			Workdir:  repoDir,
			PRNumber: pr,
			Getenv:   func(string) string { return "" },
			ViewPR: func(_ context.Context, _ string, prNum int) (PRMetadata, error) {
				return PRMetadata{
					Number:      prNum,
					Title:       "feat: " + branch,
					HeadRefName: branch,
					HeadRefOid:  sha,
					BaseRefName: "main",
					State:       "OPEN",
				}, nil
			},
			RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
				return CriticRunResult{
					Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef},
				}, nil
			},
			Git: fakeVerifyLandGit{},
			GH:  ghFake,
			CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
				return []CheckRunResult{{Command: "go test ./...", Passed: true}}, true
			},
			CleanupOptions: &session.PostMergeCleanupOptions{
				LedgerDir: ledgerDir,
				Owner:     "org",
				Repo:      "repo",
				DeleteRemoteBranchFn: func(_ context.Context, owner, repo, br string) (gh.RemoteBranchDeleteResult, error) {
					return gh.RemoteBranchDeleteResult{Owner: owner, Repo: repo, Branch: br, Deleted: true}, nil
				},
			},
		})
		if err != nil {
			t.Fatalf("RunVerifyAndLand(%s) failed: %v", branch, err)
		}
		return receipt
	}

	r1 := runLand(311, "feat/vl-dirty", "deadbeef3110")
	if !r1.Merged || r1.Status != "merged" {
		t.Fatalf("merge must succeed even when cleanup is deferred: %+v", r1)
	}
	if r1.Cleanup == nil || !r1.Cleanup.Deferred || r1.Cleanup.DeferReason != session.CleanupDeferReasonDirtyWorktree {
		t.Fatalf("expected dirty worktree defer, got %+v", r1.Cleanup)
	}
	if _, err := os.Stat(wtDirty); err != nil {
		t.Fatalf("expected dirty worktree to remain, stat err=%v", err)
	}

	// Clean the dirty file; next RunVerifyAndLand should sweep the deferred worktree.
	if err := os.Remove(untracked); err != nil {
		t.Fatalf("remove dirty file: %v", err)
	}
	r2 := runLand(312, "feat/vl-clean2", "deadbeef3120")
	if !r2.Merged || r2.Sweep == nil || r2.Sweep.Cleaned < 1 {
		t.Fatalf("expected second verify-and-land to sweep deferred worktree, got sweep=%+v", r2.Sweep)
	}
	if _, err := os.Stat(wtDirty); !os.IsNotExist(err) {
		t.Fatalf("expected previously deferred wtDirty to be removed, stat err=%v", err)
	}
}

func TestVerifyAndLand_RejectsNonConventionalPRTitle(t *testing.T) {
	_, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		PRNumber: 298,
		Workdir:  t.TempDir(),
		Getenv:   func(string) string { return "" },
		ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
			return PRMetadata{
				Number:      pr,
				Title:       "WIP: non-conventional PR title",
				HeadRefName: "feat/test",
				HeadRefOid:  "deadbeef",
				BaseRefName: "main",
				State:       "OPEN",
			}, nil
		},
	})
	if err == nil {
		t.Fatal("expected non-conventional PR title to fail RunVerifyAndLand")
	}
	if !strings.Contains(err.Error(), "Conventional Commits") {
		t.Fatalf("expected Conventional Commits error, got: %v", err)
	}
}

func TestCriticLayer1_RejectsNonConventionalPRTitle(t *testing.T) {
	findings, _, _, _, err := runCriticLayer1(
		context.Background(),
		CriticRunOptions{
			PRTitle:     "Update stuff without prefix",
			SkipLinters: true,
		},
		CriticConfig{},
		AcceptanceContract{},
		nil, nil, t.TempDir(), "HEAD", "HEAD", nil, "",
	)
	if err != nil {
		t.Fatalf("runCriticLayer1 unexpected error: %v", err)
	}
	if len(findings) == 0 {
		t.Fatal("expected blocking finding for non-conventional PR title")
	}
	if !strings.Contains(findings[0].Message, "Conventional Commits") {
		t.Fatalf("expected Conventional Commits finding message, got %q", findings[0].Message)
	}
}
