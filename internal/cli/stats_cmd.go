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

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

type statsCollector func(context.Context, bsq.StatsOptions, *bsq.StatsDeps) (bsq.StatsReport, error)

func runStatsCmd(args []string, stdout, stderr io.Writer, collector statsCollector) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if collector == nil {
		collector = bsq.CollectStats
	}

	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scopeFlag := fs.String("scope", string(bsq.StatsScopeRepo), "aggregation scope: repo, project, user, or team")
	projectFlag := fs.String("project", "", "project tag to aggregate across fleet repos (defaults to BSQ_PROJECT)")
	repoFlag := fs.String("repo", "", "explicit GitHub repository (owner/repo)")
	workdirFlag := fs.String("workdir", ".", "working directory for repo, ledger, and bsq.env resolution")
	sinceFlag := fs.String("since", bsq.DefaultStatsWindow, "time window: 24h, 7d, 30d, all, or positive duration")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	noCacheFlag := fs.Bool("no-cache", false, "bypass transcript and GitHub PR rollup caches")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: bsq stats [--scope repo|project|user|team] [--project <name>] [--repo <owner/repo>] [--workdir <dir>] [--since 24h|7d|30d|all] [--json] [--no-cache]")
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

	scope, err := bsq.ParseStatsScope(*scopeFlag)
	if err != nil {
		fmt.Fprintf(stderr, "bsq stats: %v\n", err)
		return 2
	}

	if _, _, err := bsq.ParseStatsSince(*sinceFlag, time.Now().UTC()); err != nil {
		fmt.Fprintf(stderr, "bsq stats: %v\n", err)
		return 2
	}

	opts := bsq.StatsOptions{
		Scope:   scope,
		Project: strings.TrimSpace(*projectFlag),
		Repo:    strings.TrimSpace(*repoFlag),
		Workdir: strings.TrimSpace(*workdirFlag),
		Since:   strings.TrimSpace(*sinceFlag),
		JSON:    *jsonFlag,
		NoCache: *noCacheFlag,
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

	fmt.Fprint(stdout, bsq.FormatStatsText(report))
	return 0
}
