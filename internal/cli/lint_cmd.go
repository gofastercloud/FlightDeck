package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

type linterSuiteRunner func(context.Context, flightdeck.LinterRunOptions) (flightdeck.LinterSuiteResult, error)

func runLintCmd(args []string, stdout, stderr io.Writer, runner linterSuiteRunner) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if runner == nil {
		runner = flightdeck.RunLinters
	}

	fs := flag.NewFlagSet("lint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	workdirFlag := fs.String("workdir", ".", "repository working directory to lint")
	orgPackFlag := fs.String("org-pack", "", "optional read-only organisation pack directory (defaults to BSQ_ORG_PACK_DIR)")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	changedOnlyFlag := fs.Bool("changed-only", false, "only lint files changed against HEAD/base when applicable")
	skipBuiltinFlag := fs.Bool("skip-builtin", false, "skip built-in language linters and run only declarative linters.json")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	opts := flightdeck.LinterRunOptions{
		Workdir:     strings.TrimSpace(*workdirFlag),
		OrgPackDir:  strings.TrimSpace(*orgPackFlag),
		ChangedOnly: *changedOnlyFlag,
		SkipBuiltin: *skipBuiltinFlag,
		Getenv:      os.Getenv,
	}

	res, err := runner(context.Background(), opts)
	if err != nil {
		fmt.Fprintf(stderr, "bsq lint: %v\n", err)
		return 1
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(res); encErr != nil {
			fmt.Fprintf(stderr, "bsq lint: encode json: %v\n", encErr)
			return 1
		}
	} else {
		renderLintSummary(stdout, res)
	}

	if !res.Passed {
		return 1
	}
	return 0
}

func renderLintSummary(w io.Writer, res flightdeck.LinterSuiteResult) {
	for _, r := range res.Results {
		status := "PASS"
		detail := r.Summary
		switch {
		case r.Skipped:
			status = "SKIP"
			detail = r.SkipReason
		case !r.Passed && r.Severity == flightdeck.SeverityBlocking:
			status = "FAIL"
		case !r.Passed:
			status = "WARN"
		}
		if detail != "" {
			fmt.Fprintf(w, "[%s] %-16s (%s) %s\n", status, r.Name, strings.ToLower(string(r.Severity)), detail)
		} else {
			fmt.Fprintf(w, "[%s] %-16s (%s)\n", status, r.Name, strings.ToLower(string(r.Severity)))
		}
		for _, d := range r.Diagnostics {
			loc := d.File
			if d.Line > 0 {
				loc = fmt.Sprintf("%s:%d", d.File, d.Line)
				if d.Column > 0 {
					loc = fmt.Sprintf("%s:%d", loc, d.Column)
				}
			}
			if loc != "" {
				fmt.Fprintf(w, "  %s: %s\n", loc, d.Message)
			} else {
				fmt.Fprintf(w, "  %s\n", d.Message)
			}
		}
	}
	if res.Passed {
		fmt.Fprintf(w, "lint: PASS (%d blocking, %d advisory)\n", len(res.BlockingFindings), len(res.AdvisoryFindings))
	} else {
		fmt.Fprintf(w, "lint: FAIL (%d blocking, %d advisory)\n", len(res.BlockingFindings), len(res.AdvisoryFindings))
	}
}
