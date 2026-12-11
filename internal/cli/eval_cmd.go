package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/eval"
)

func evalUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq eval [flags]

Run the deterministic 5-task BorderSquirrel golden benchmark harness.

Flags:
  --json             Emit structured JSON output
  --baseline PATH    Compare current run against a saved JSON baseline report
  --save PATH        Write JSON report to PATH
  --task ID          Run only the named task (`+strings.Join(eval.AllTaskIDs(), ", ")+`)`)
}

func runEvalCmd(args []string, version string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		jsonOut      bool
		baselinePath string
		savePath     string
		taskID       string
	)
	fs.BoolVar(&jsonOut, "json", false, "emit structured JSON output")
	fs.StringVar(&baselinePath, "baseline", "", "compare against saved JSON baseline report")
	fs.StringVar(&savePath, "save", "", "write JSON report to file")
	fs.StringVar(&taskID, "task", "", "filter to a single task ID")
	fs.Usage = func() { evalUsage(stderr) }

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bsq eval: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}

	var baseline *eval.Report
	if strings.TrimSpace(baselinePath) != "" {
		loaded, err := eval.LoadReport(strings.TrimSpace(baselinePath))
		if err != nil {
			fmt.Fprintf(stderr, "bsq eval: %v\n", err)
			return 1
		}
		baseline = &loaded
	}

	report, err := eval.Run(eval.Options{
		Task:     strings.TrimSpace(taskID),
		Baseline: baseline,
		Version:  version,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq eval: %v\n", err)
		return 1
	}

	if strings.TrimSpace(savePath) != "" {
		if err := eval.SaveReport(strings.TrimSpace(savePath), report); err != nil {
			fmt.Fprintf(stderr, "bsq eval: %v\n", err)
			return 1
		}
	}

	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bsq eval: encode json: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprint(stdout, eval.FormatText(report))
	}

	if !report.AllPassed() {
		return 1
	}
	return 0
}
