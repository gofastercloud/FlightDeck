package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/report"
)

type statsCollector func(context.Context, report.StatsOptions, *report.StatsDeps) (report.StatsReport, error)

func runStatsCmd(args []string, stdout, stderr io.Writer, collector statsCollector) int {
	stdout, stderr = defaultStdio(stdout, stderr)
	if collector == nil {
		collector = report.CollectStats
	}

	fs := newFlagSet("stats", stderr)
	scopeFlag := fs.String("scope", string(report.StatsScopeRepo), "aggregation scope: repo, project, user, or team")
	projectFlag := fs.String("project", "", "project tag to aggregate across fleet repos (defaults to BSQ_PROJECT)")
	repoFlag := fs.String("repo", "", "explicit GitHub repository (owner/repo)")
	workdirFlag := fs.String("workdir", ".", "working directory for repo, ledger, and bsq.env resolution")
	sinceFlag := fs.String("since", report.DefaultStatsWindow, "time window: 24h, 7d, 30d, all, or positive duration")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	noCacheFlag := fs.Bool("no-cache", false, "bypass transcript and GitHub PR rollup caches")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: bsq stats [--scope repo|project|user|team] [--project <name>] [--repo <owner/repo>] [--workdir <dir>] [--since 24h|7d|30d|all] [--json] [--no-cache]")
		fs.PrintDefaults()
	}

	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	if rest := fs.Args(); len(rest) > 0 {
		fmt.Fprintf(stderr, "bsq stats: unexpected extra arguments: %s\n", strings.Join(rest, " "))
		return 2
	}

	scope, err := report.ParseStatsScope(*scopeFlag)
	if err != nil {
		fmt.Fprintf(stderr, "bsq stats: %v\n", err)
		return 2
	}

	if _, _, err := report.ParseStatsSince(*sinceFlag, time.Now().UTC()); err != nil {
		fmt.Fprintf(stderr, "bsq stats: %v\n", err)
		return 2
	}

	opts := report.StatsOptions{
		Scope:   scope,
		Project: strings.TrimSpace(*projectFlag),
		Repo:    strings.TrimSpace(*repoFlag),
		Workdir: strings.TrimSpace(*workdirFlag),
		Since:   strings.TrimSpace(*sinceFlag),
		JSON:    *jsonFlag,
		NoCache: *noCacheFlag,
	}

	rep, err := collector(context.Background(), opts, nil)
	if err != nil {
		fmt.Fprintf(stderr, "bsq stats: %v\n", err)
		return 1
	}

	if *jsonFlag {
		return writeJSON(stdout, stderr, "bsq stats", rep)
	}

	fmt.Fprint(stdout, report.FormatStatsText(rep))
	return 0
}
