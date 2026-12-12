package cli

import (
	"errors"
	"flag"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/session"
	"io"
	"os"
	"strings"
)

func backfillUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq backfill [flags]

Flags:
  --acorn <name>      Acorn cartridge name (defaults to BSQ_ACORN / .bsq.env)
  --workdir <dir>     Target repository directory (default .)
  --org-pack <dir>      Optional organisation pack directory (defaults to BSQ_ORG_PACK_DIR)
  --worker-model <id>   Override target worker/builder model for CTO delegation
  --critic-model <id>   Override target critic model for CTO review delegation
  --session <name>      Optional live Rex session to dispatch instruction into
  --dry-run           Print rendered declarative instruction without dispatching
  --json              Emit structured JSON payload`)
}

func runBackfillSubcommand(args []string, stdout, stderr io.Writer) int {
	return runBackfillSubcommandWithRunner(args, stdout, stderr, session.RunBackfill)
}

func runBackfillSubcommandWithRunner(
	args []string,
	stdout, stderr io.Writer,
	runner func(session.BackfillOptions, io.Writer) (session.BackfillPlan, error),
) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if runner == nil {
		runner = session.RunBackfill
	}

	fs := flag.NewFlagSet("backfill", flag.ContinueOnError)
	fs.SetOutput(stderr)
	acornFlag := fs.String("acorn", "", "Acorn cartridge name")
	workdirFlag := fs.String("workdir", ".", "target repository directory")
	orgPackFlag := fs.String("org-pack", "", "optional organisation pack directory")
	workerModelFlag := fs.String("worker-model", "", "override target worker/builder model")
	criticModelFlag := fs.String("critic-model", "", "override target critic model")
	sessionFlag := fs.String("session", "", "optional live Rex session to dispatch instruction into")
	dryRunFlag := fs.Bool("dry-run", false, "print rendered declarative instruction without dispatching")
	jsonFlag := fs.Bool("json", false, "emit structured JSON payload")
	fs.Usage = func() { backfillUsage(stderr) }

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bsq backfill: unexpected argument %q\n", fs.Arg(0))
		backfillUsage(stderr)
		return 2
	}

	opts := session.BackfillOptions{
		Acorn:       strings.TrimSpace(*acornFlag),
		Workdir:     strings.TrimSpace(*workdirFlag),
		OrgPackDir:  strings.TrimSpace(*orgPackFlag),
		WorkerModel: strings.TrimSpace(*workerModelFlag),
		CriticModel: strings.TrimSpace(*criticModelFlag),
		Session:     strings.TrimSpace(*sessionFlag),
		DryRun:      *dryRunFlag,
		JSON:        *jsonFlag,
		Getenv:      os.Getenv,
	}

	if _, err := runner(opts, stdout); err != nil {
		fmt.Fprintf(stderr, "bsq backfill: %v\n", err)
		return 1
	}
	return 0
}
