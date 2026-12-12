package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/session"
)

func TestRunGCCmd_DryRunAndJSON(t *testing.T) {
	t.Parallel()
	var gotOpts session.GCOptions
	var stdout, stderr bytes.Buffer
	code := runGCCmdWith([]string{"--workdir", "/tmp/repo", "--default-branch", "main", "--dry-run", "--skip-remote-pr-check", "--json"}, &stdout, &stderr,
		func(_ context.Context, opts session.GCOptions) (session.GCResult, error) {
			gotOpts = opts
			return session.GCResult{
				Workdir:          opts.Workdir,
				DefaultBranch:    "main",
				DryRun:           opts.DryRun,
				WorktreesChecked: 2,
				BranchesChecked:  3,
			}, nil
		})
	if code != 0 {
		t.Fatalf("runGCCmdWith exit=%d stderr=%s", code, stderr.String())
	}
	if gotOpts.Workdir != "/tmp/repo" || gotOpts.DefaultBranch != "main" || !gotOpts.DryRun || !gotOpts.SkipRemotePRCheck {
		t.Fatalf("unexpected GCOptions: %+v", gotOpts)
	}
	var decoded session.GCResult
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatalf("decode JSON: %v\nout=%s", err, stdout.String())
	}
	if !decoded.DryRun || decoded.WorktreesChecked != 2 || decoded.BranchesChecked != 3 {
		t.Fatalf("unexpected decoded GCResult: %+v", decoded)
	}
}

func TestInternalGC_Help(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runCLIForTest(nil, "internal", "gc", "--help")
	if code != 0 {
		t.Fatalf("bsq internal gc --help exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "-dry-run") {
		t.Fatalf("expected -dry-run in help output, got:\n%s", stderr)
	}
}
