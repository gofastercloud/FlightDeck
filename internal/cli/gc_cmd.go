package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/session"
)

func runGCCmd(args []string, stdout, stderr io.Writer) int {
	return runGCCmdWith(args, stdout, stderr, session.RunGC)
}

func runGCCmdWith(
	args []string,
	stdout, stderr io.Writer,
	runFn func(context.Context, session.GCOptions) (session.GCResult, error),
) int {
	stdout, stderr = defaultStdio(stdout, stderr)
	if runFn == nil {
		runFn = session.RunGC
	}
	fs := newFlagSet("internal gc", stderr)
	workdirFlag := fs.String("workdir", ".", "git repository working directory")
	defaultBranchFlag := fs.String("default-branch", "", "default branch name (auto-detected when omitted)")
	dryRunFlag := fs.Bool("dry-run", false, "preview candidate worktree and branch removals without deleting")
	skipRemotePRFlag := fs.Bool("skip-remote-pr-check", false, "skip GitHub PR checks (offline/local-only)")
	jsonFlag := fs.Bool("json", false, "output GC result as JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	res, err := runFn(context.Background(), session.GCOptions{
		Workdir:           strings.TrimSpace(*workdirFlag),
		DefaultBranch:     strings.TrimSpace(*defaultBranchFlag),
		DryRun:            *dryRunFlag,
		SkipRemotePRCheck: *skipRemotePRFlag,
	})
	if err != nil {
		return errExit(stderr, "bsq internal gc", err)
	}
	if *jsonFlag {
		return writeJSON(stdout, stderr, "bsq internal gc", res)
	}
	fmt.Fprint(stdout, session.RenderGCSummary(res))
	return 0
}
