package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

type summaryCollector func(context.Context, flightdeck.SummaryOptions, flightdeck.SummaryDeps) (flightdeck.SummaryReport, error)

func runSummaryCmd(args []string, stdout, stderr io.Writer, collector summaryCollector) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if collector == nil {
		collector = flightdeck.CollectSummary
	}

	fs := flag.NewFlagSet("summary", flag.ContinueOnError)
	fs.SetOutput(stderr)
	limitFlag := fs.Int("n", flightdeck.DefaultSummaryLimit, "number of Shipped and Up Next items to show")
	projectFlag := fs.String("project", "", "project tag to aggregate across fleet repos (defaults to BSQ_PROJECT / FLIGHTDECK_PROJECT)")
	repoFlag := fs.String("repo", "", "explicit GitHub repository (owner/repo)")
	workdirFlag := fs.String("workdir", ".", "working directory for repo and .bsq.env resolution")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: bsq summary [N] [--project <name>] [--repo <owner/repo>] [--workdir <dir>] [--json] [-n N]")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	nFlagSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "n" {
			nFlagSet = true
		}
	})

	limit := *limitFlag
	rest := fs.Args()
	if len(rest) > 1 {
		fmt.Fprintf(stderr, "bsq summary: unexpected extra arguments: %s\n", strings.Join(rest[1:], " "))
		return 2
	}
	if len(rest) == 1 {
		if nFlagSet {
			fmt.Fprintln(stderr, "bsq summary: cannot specify both positional N and -n")
			return 2
		}
		parsed, err := strconv.Atoi(strings.TrimSpace(rest[0]))
		if err != nil {
			fmt.Fprintf(stderr, "bsq summary: invalid limit %q: must be a positive integer\n", rest[0])
			return 2
		}
		limit = parsed
	}
	if limit < 1 {
		fmt.Fprintf(stderr, "bsq summary: limit must be >= 1, got %d\n", limit)
		return 2
	}

	opts := flightdeck.SummaryOptions{
		Limit:   limit,
		Project: strings.TrimSpace(*projectFlag),
		Repo:    strings.TrimSpace(*repoFlag),
		Workdir: strings.TrimSpace(*workdirFlag),
		JSON:    *jsonFlag,
	}

	report, err := collector(context.Background(), opts, flightdeck.SummaryDeps{})
	if err != nil {
		fmt.Fprintf(stderr, "bsq summary: %v\n", err)
		return 1
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bsq summary: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprint(stdout, flightdeck.FormatSummaryText(report))
	return 0
}
