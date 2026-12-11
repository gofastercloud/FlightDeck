package bsq

import (
	"context"
	"encoding/json"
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
	dir := t.TempDir()
	gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}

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
		GH:  gh,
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
	if len(gh.comments) != 1 || gh.comments[0] != "Approved by CTO" {
		t.Fatalf("expected Approved by CTO comment, got %v", gh.comments)
	}
	if len(gh.mergeCalls) != 1 {
		t.Fatalf("expected 1 merge call, got %d", len(gh.mergeCalls))
	}
	args := strings.Join(BuildGHMergeArgs(gh.mergeCalls[0]), " ")
	if !strings.Contains(args, "--squash") || !strings.Contains(args, "--match-head-commit deadbeef1234") {
		t.Fatalf("unexpected merge args: %s", args)
	}
	if strings.Contains(args, "--delete-branch") {
		t.Fatalf("merge args must omit --delete-branch: %s", args)
	}
}

func TestVerifyAndLand_CriticBounceThenPass(t *testing.T) {
	dir := t.TempDir()
	gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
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
		GH:  gh,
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
	dir := t.TempDir()
	gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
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
		GH:  gh,
	})
	if err == nil {
		t.Fatal("expected max-bounces failure, got nil")
	}
	if receipt.Status != "failed" || receipt.Stage != "critic" || receipt.Bounces != 2 || receipt.Merged {
		t.Fatalf("unexpected max-bounces receipt: %+v", receipt)
	}
	if len(gh.mergeCalls) != 0 || len(gh.comments) != 0 {
		t.Fatalf("must not comment or merge on critic failure")
	}
}

func TestVerifyAndLand_CIFailureAbort(t *testing.T) {
	dir := t.TempDir()
	gh := &fakeVerifyLandGH{ciStatus: MQGHChecksFailed, ciSummary: "unit-tests failed"}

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
		GH:  gh,
	})
	if err == nil {
		t.Fatal("expected CI failure error, got nil")
	}
	if receipt.Status != "failed" || receipt.Stage != "ci" || receipt.CIStatus != "FAILED" || receipt.Merged {
		t.Fatalf("unexpected CI failure receipt: %+v", receipt)
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("must not merge on CI failure")
	}
}

func TestVerifyAndLand_HumanApprovalEscalationCard(t *testing.T) {
	dir := t.TempDir()
	gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}

	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:     dir,
		PRNumber:    106,
		MergePolicy: MergePolicyHumanApproval,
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
		GH:  gh,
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
	if len(gh.mergeCalls) != 0 || len(gh.comments) != 0 {
		t.Fatalf("human-approval must not comment or merge")
	}
}

func TestVerifyAndLand_DryRunAndReceiptFormats(t *testing.T) {
	dir := t.TempDir()
	gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}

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
		GH:  gh,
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
	if len(gh.comments) != 0 || len(gh.mergeCalls) != 0 {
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
	dir := t.TempDir()
	gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:     dir,
		PRNumber:    115,
		MergePolicy: MergePolicyHumanApproval,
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
		GH:  gh,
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
	dir := t.TempDir()
	gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
	receipt, err := RunVerifyAndLand(context.Background(), VerifyAndLandOptions{
		Workdir:     dir,
		PRNumber:    116,
		MergePolicy: MergePolicyAuto,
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
		GH:  gh,
		CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
			return nil, true
		},
	})
	if err != nil {
		t.Fatalf("RunVerifyAndLand failed: %v", err)
	}
	if !receipt.Merged || len(gh.mergeCalls) != 1 || gh.mergeCalls[0].ApprovedBy != "Alice <alice@acme.io>" {
		t.Fatalf("expected ApprovedBy propagated to MergePR, got %+v", gh.mergeCalls)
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
