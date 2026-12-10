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
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

type statsCollector func(context.Context, flightdeck.StatsOptions, *flightdeck.StatsDeps) (flightdeck.StatsReport, error)

func runStatsCmd(args []string, stdout, stderr io.Writer, collector statsCollector) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if collector == nil {
		collector = flightdeck.CollectStats
	}

	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scopeFlag := fs.String("scope", string(flightdeck.StatsScopeRepo), "aggregation scope: repo, project, user, or team")
	projectFlag := fs.String("project", "", "project tag to aggregate across fleet repos (defaults to BSQ_PROJECT / FLIGHTDECK_PROJECT)")
	repoFlag := fs.String("repo", "", "explicit GitHub repository (owner/repo)")
	workdirFlag := fs.String("workdir", ".", "working directory for repo, ledger, and .bsq.env resolution")
	sinceFlag := fs.String("since", flightdeck.DefaultStatsWindow, "time window: 24h, 7d, 30d, all, or positive duration")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: bsq stats [--scope repo|project|user|team] [--project <name>] [--repo <owner/repo>] [--workdir <dir>] [--since 24h|7d|30d|all] [--json]")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if rest := fs.Args(); len(rest) > 0 {
		fmt.Fprintf(stderr, "bsq stats: unexpected extra arguments: %s\n", strings.Join(rest, " "))
		return 2
	}

	scope, err := flightdeck.ParseStatsScope(*scopeFlag)
	if err != nil {
		fmt.Fprintf(stderr, "bsq stats: %v\n", err)
		return 2
	}

	if _, _, err := flightdeck.ParseStatsSince(*sinceFlag, time.Now().UTC()); err != nil {
		fmt.Fprintf(stderr, "bsq stats: %v\n", err)
		return 2
	}

	opts := flightdeck.StatsOptions{
		Scope:   scope,
		Project: strings.TrimSpace(*projectFlag),
		Repo:    strings.TrimSpace(*repoFlag),
		Workdir: strings.TrimSpace(*workdirFlag),
		Since:   strings.TrimSpace(*sinceFlag),
		JSON:    *jsonFlag,
	}

	report, err := collector(context.Background(), opts, nil)
	if err != nil {
		fmt.Fprintf(stderr, "bsq stats: %v\n", err)
		return 1
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bsq stats: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprint(stdout, flightdeck.FormatStatsText(report))
	return 0
}
