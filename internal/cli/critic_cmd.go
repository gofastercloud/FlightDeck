package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
)

func runCriticCmd(args []string, stdout, stderr io.Writer) int {
	stdout, stderr = defaultStdio(stdout, stderr)
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		criticUsage(stderr)
		if len(args) == 0 {
			return 2
		}
		return 0
	}

	sub := args[0]
	rest := args[1:]
	switch sub {
	case "record":
		return runCriticRecordCmd(rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "bsq critic: unknown subcommand %q\n", sub)
		criticUsage(stderr)
		return 2
	}
}

func criticUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: bsq critic <subcommand> [flags]")
	fmt.Fprintln(w, "\nSubcommands:")
	fmt.Fprintln(w, "  record    Record a Critic verdict into .bsq/verdicts/ and ledger.jsonl")
}

func runCriticRecordCmd(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("critic record", stderr)
	prFlag := fs.Int("pr", 0, "pull request number (sets task_id to pr-<N> if --task-id is omitted)")
	taskIDFlag := fs.String("task-id", "", "task ID (defaults to pr-<N> when --pr is set)")
	verdictFlag := fs.String("verdict", "", "critic verdict: PASS or FAIL (required)")
	bouncesFlag := fs.Int("bounces", 0, "number of prior FAIL bounce rounds before PASS")
	summaryFlag := fs.String("summary", "", "concise verdict summary")
	modelFlag := fs.String("model", "", "critic model name (defaults to manual)")
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	diffSHAFlag := fs.String("diff-sha", "", "optional diff/head commit SHA (40-64 hex chars)")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: bsq critic record --pr <N> --verdict PASS|FAIL [--bounces N] [--summary TEXT] [--model MODEL] [--workdir DIR] [--json]")
		fs.PrintDefaults()
	}

	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if rest := fs.Args(); len(rest) > 0 {
		fmt.Fprintf(stderr, "bsq critic record: unexpected extra arguments: %s\n", strings.Join(rest, " "))
		return 2
	}

	res, err := gate.RecordCriticVerdict(gate.RecordCriticVerdictOptions{
		Workdir: strings.TrimSpace(*workdirFlag),
		PR:      *prFlag,
		TaskID:  strings.TrimSpace(*taskIDFlag),
		Verdict: gate.CriticVerdictStatus(strings.ToUpper(strings.TrimSpace(*verdictFlag))),
		Bounces: *bouncesFlag,
		Summary: strings.TrimSpace(*summaryFlag),
		Model:   strings.TrimSpace(*modelFlag),
		DiffSHA: strings.TrimSpace(*diffSHAFlag),
		Session: bsq.ResolveSessionEnv(os.Getenv),
		Getenv:  os.Getenv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq critic record: %v\n", err)
		return 2
	}

	if *jsonFlag {
		return writeJSON(stdout, stderr, "bsq critic record", res)
	}

	fmt.Fprintf(stdout, "Recorded %s (%s) attempt=%d (%d receipt(s)) -> %s\n",
		res.TaskID, res.Verdict.Verdict, res.Verdict.Attempt, len(res.Recorded), res.VerdictPaths[len(res.VerdictPaths)-1])
	return 0
}
