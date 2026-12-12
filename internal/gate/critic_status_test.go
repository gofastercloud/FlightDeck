package gate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMapVerdictToCommitStatus(t *testing.T) {
	if state, ok := MapVerdictToCommitStatus(VerdictPass); !ok || state != "success" {
		t.Fatalf("PASS = (%q, %v), want (success, true)", state, ok)
	}
	if state, ok := MapVerdictToCommitStatus(VerdictFail); !ok || state != "failure" {
		t.Fatalf("FAIL = (%q, %v), want (failure, true)", state, ok)
	}
	if state, ok := MapVerdictToCommitStatus("PENDING"); ok || state != "" {
		t.Fatalf("PENDING = (%q, %v), want (\"\", false)", state, ok)
	}
}

func TestFormatCriticStatusDescription_Bounded140(t *testing.T) {
	longTask := strings.Repeat("task-", 40)
	desc := FormatCriticStatusDescription(CriticVerdict{
		TaskID:  longTask,
		Verdict: VerdictPass,
		Attempt: 2,
	})
	if len(desc) > maxCommitStatusDescriptionLen {
		t.Fatalf("description length %d exceeds %d: %q", len(desc), maxCommitStatusDescriptionLen, desc)
	}
	if !strings.HasSuffix(desc, "...") {
		t.Fatalf("expected truncated description to end with ..., got %q", desc)
	}
}

func TestPostCriticCommitStatus_GracefulSkips(t *testing.T) {
	t.Run("missing head_sha", func(t *testing.T) {
		res, err := PostCriticCommitStatus(context.Background(), CriticStatusPostOptions{
			Workdir: t.TempDir(),
			Verdict: CriticVerdict{TaskID: "t1", Verdict: VerdictPass},
		})
		if err != nil {
			t.Fatalf("expected nil error on missing head_sha, got %v", err)
		}
		if !res.Skipped || res.Posted || res.Warning == "" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("non-terminal verdict", func(t *testing.T) {
		res, err := PostCriticCommitStatus(context.Background(), CriticStatusPostOptions{
			Workdir: t.TempDir(),
			HeadSHA: "abc1234",
			Verdict: CriticVerdict{TaskID: "t1", Verdict: "UNKNOWN"},
		})
		if err != nil {
			t.Fatalf("expected nil error on non-terminal verdict, got %v", err)
		}
		if !res.Skipped || res.Posted {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("no git origin remote", func(t *testing.T) {
		res, err := PostCriticCommitStatus(context.Background(), CriticStatusPostOptions{
			Workdir: t.TempDir(),
			HeadSHA: "deadbeef1234",
			Verdict: CriticVerdict{TaskID: "t1", Verdict: VerdictPass, Attempt: 1},
		})
		if err != nil {
			t.Fatalf("expected graceful nil error without origin remote, got %v", err)
		}
		if !res.Skipped || res.Posted || res.Warning == "" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

func TestPostCriticCommitStatus_InjectableRunner(t *testing.T) {
	for _, tc := range []struct {
		name      string
		verdict   CriticVerdictStatus
		wantState string
	}{
		{"pass", VerdictPass, "success"},
		{"fail", VerdictFail, "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotOwner, gotRepo, gotSHA, gotState, gotCtx, gotDesc string
			res, err := PostCriticCommitStatus(context.Background(), CriticStatusPostOptions{
				Workdir: t.TempDir(),
				Owner:   "acme",
				Repo:    "widget",
				HeadSHA: "0123456789abcdef0123456789abcdef01234567",
				Verdict: CriticVerdict{
					TaskID:           "pr-42",
					Verdict:          tc.verdict,
					Attempt:          1,
					BlockingFindings: []BlockingFinding{{Code: "TEST"}},
				},
				APIRunner: func(_ context.Context, _, owner, repo, sha, state, statusCtx, desc, _ string) error {
					gotOwner, gotRepo, gotSHA, gotState, gotCtx, gotDesc = owner, repo, sha, state, statusCtx, desc
					return nil
				},
			})
			if err != nil {
				t.Fatalf("PostCriticCommitStatus failed: %v", err)
			}
			if !res.Posted || res.Skipped {
				t.Fatalf("expected Posted=true Skipped=false, got %+v", res)
			}
			if gotOwner != "acme" || gotRepo != "widget" || gotSHA != "0123456789abcdef0123456789abcdef01234567" {
				t.Fatalf("unexpected target: %s/%s@%s", gotOwner, gotRepo, gotSHA)
			}
			if gotState != tc.wantState || gotCtx != CriticStatusContext || gotDesc == "" {
				t.Fatalf("unexpected status payload: state=%q ctx=%q desc=%q", gotState, gotCtx, gotDesc)
			}
		})
	}

	t.Run("runner error propagates with warning", func(t *testing.T) {
		res, err := PostCriticCommitStatus(context.Background(), CriticStatusPostOptions{
			Workdir: t.TempDir(),
			Owner:   "acme",
			Repo:    "widget",
			HeadSHA: "deadbeef",
			Verdict: CriticVerdict{TaskID: "pr-9", Verdict: VerdictFail, Attempt: 1},
			APIRunner: func(context.Context, string, string, string, string, string, string, string, string) error {
				return errors.New("network unreachable")
			},
		})
		if err == nil {
			t.Fatal("expected error from failing APIRunner")
		}
		if res.Posted || res.Warning == "" {
			t.Fatalf("expected Posted=false and non-empty warning, got %+v", res)
		}
	})
}

func TestReviewModeCritic_PostsStatusBestEffort(t *testing.T) {
	dir := t.TempDir()
	verdict := CriticVerdict{
		SchemaVersion: VerdictSchemaVersion,
		TaskID:        "pr-371",
		Verdict:       VerdictPass,
		Attempt:       1,
		DiffSHA:       strings.Repeat("a", 64),
		HeadSHA:       "cafebabe1234567890",
		CriticModel:   "test-model",
		CreatedAt:     time.Now().UTC(),
	}
	if err := WriteCriticVerdict(dir, verdict); err != nil {
		t.Fatalf("WriteCriticVerdict: %v", err)
	}
	called := false
	var postedOpts CriticStatusPostOptions
	label, cmd, err := buildReviewCommand(ReviewOptions{
		Workdir: dir,
		Mode:    ReviewModeCritic,
		StatusRunner: func(_ context.Context, opts CriticStatusPostOptions) (CriticStatusResult, error) {
			called = true
			postedOpts = opts
			return CriticStatusResult{Posted: true, Context: CriticStatusContext, State: "success", HeadSHA: opts.HeadSHA}, nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("buildReviewCommand: %v", err)
	}
	if label != "review:critic" || len(cmd) == 0 {
		t.Fatalf("unexpected label/cmd: %q %v", label, cmd)
	}
	if !called {
		t.Fatal("expected ReviewModeCritic to invoke StatusRunner")
	}
	if postedOpts.HeadSHA != "cafebabe1234567890" || postedOpts.Verdict.Verdict != VerdictPass {
		t.Fatalf("unexpected posted status opts: %+v", postedOpts)
	}
}
