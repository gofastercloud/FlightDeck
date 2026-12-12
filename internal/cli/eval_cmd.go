package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/eval"
	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

func evalUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq eval [flags]

Run the deterministic 5-task BorderSquirrel golden benchmark harness.

Flags:
  --json                 Emit structured JSON output
  --baseline PATH        Baseline JSON path (default .bsq/eval-baseline.json with --compare/--save-baseline)
  --compare [PATH]       Compare current run against a baseline snapshot and check regressions
  --save-baseline [PATH] Write compact JSON baseline snapshot (default .bsq/eval-baseline.json)
  --save PATH            Write full JSON report to PATH
  --fail-on-regression   Exit non-zero if --compare detects a regression
  --branch NAME          Optional branch label recorded in saved baseline snapshots
  --task ID              Run only the named task (`+strings.Join(eval.AllTaskIDs(), ", ")+`)`)
}

func runEvalCmd(args []string, version string, stdout, stderr io.Writer) int {
	fs := newFlagSet("eval", stderr)

	var (
		jsonOut          bool
		baselinePath     string
		compareFlag      bool
		saveBaselineFlag bool
		savePath         string
		failOnRegression bool
		branch           string
		taskID           string
	)
	fs.BoolVar(&jsonOut, "json", false, "emit structured JSON output")
	fs.StringVar(&baselinePath, "baseline", "", "baseline JSON path")
	fs.BoolVar(&compareFlag, "compare", false, "compare current run against baseline snapshot")
	fs.BoolVar(&saveBaselineFlag, "save-baseline", false, "write compact JSON baseline snapshot")
	fs.StringVar(&savePath, "save", "", "write JSON report to file")
	fs.BoolVar(&failOnRegression, "fail-on-regression", false, "exit non-zero if regressions are detected")
	fs.StringVar(&branch, "branch", "", "branch label recorded in saved baseline snapshots")
	fs.StringVar(&taskID, "task", "", "filter to a single task ID")
	fs.Usage = func() { evalUsage(stderr) }

	normArgs := normalizeOptionalPathFlags(args, "--compare", "--save-baseline")
	if code, ok := parseFlags(fs, normArgs); !ok {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bsq eval: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}

	resolvedBaselinePath := strings.TrimSpace(baselinePath)
	if (compareFlag || saveBaselineFlag) && resolvedBaselinePath == "" {
		resolvedBaselinePath = telemetry.DefaultBaselineRelPath
	}

	var baselineSnap *telemetry.BaselineSnapshot
	if compareFlag || strings.TrimSpace(baselinePath) != "" && !saveBaselineFlag {
		loaded, err := eval.LoadBaseline(resolvedBaselinePath)
		if err != nil {
			fmt.Fprintf(stderr, "bsq eval: %v\n", err)
			return 1
		}
		baselineSnap = &loaded
	}

	report, err := eval.Run(eval.Options{
		Task:             strings.TrimSpace(taskID),
		BaselineSnapshot: baselineSnap,
		Version:          version,
		Branch:           strings.TrimSpace(branch),
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq eval: %v\n", err)
		return 1
	}

	if saveBaselineFlag {
		if err := eval.SaveBaseline(resolvedBaselinePath, report, strings.TrimSpace(branch)); err != nil {
			fmt.Fprintf(stderr, "bsq eval: %v\n", err)
			return 1
		}
	}

	if strings.TrimSpace(savePath) != "" {
		if err := eval.SaveReport(strings.TrimSpace(savePath), report); err != nil {
			fmt.Fprintf(stderr, "bsq eval: %v\n", err)
			return 1
		}
	}

	if jsonOut {
		if code := writeJSON(stdout, stderr, "bsq eval", report); code != 0 {
			return code
		}
	} else {
		fmt.Fprint(stdout, eval.FormatText(report))
	}

	if !report.AllPassed() {
		return 1
	}
	if failOnRegression && report.BaselineDiff != nil && report.BaselineDiff.HasRegression {
		return 1
	}
	return 0
}

// normalizeOptionalPathFlags rewrites `--flag value` and `--flag=value` for
// boolean-or-path flags into `--flag --baseline value` so Go's flag package
// accepts both `--compare` and `--compare path/to/baseline.json`.
func normalizeOptionalPathFlags(args []string, flags ...string) []string {
	flagSet := make(map[string]bool, len(flags))
	for _, f := range flags {
		flagSet[f] = true
	}
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		matched := false
		for f := range flagSet {
			if strings.HasPrefix(arg, f+"=") {
				val := strings.TrimPrefix(arg, f+"=")
				out = append(out, f)
				if val != "" {
					out = append(out, "--baseline", val)
				}
				matched = true
				break
			}
			if arg == f {
				out = append(out, f)
				if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					out = append(out, "--baseline", args[i+1])
					i++
				}
				matched = true
				break
			}
		}
		if !matched {
			out = append(out, arg)
		}
	}
	return out
}
