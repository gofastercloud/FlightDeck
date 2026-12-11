// Command cli implements the `bsq` (compatibility symlink: `flightdeck`)
// BorderSquirrel Rex + Chief of Staff workspace binary (Google Antigravity `agy`
// default or Claude Code Agent Teams via `--backend claude`):
//
//	bsq up [WORKDIR] [OWNER/REPO...]   Launch 4-pane BS-<repo> workspace (or tab in live BS-PM-<project>)
//	bsq promote --project <X>          Convert live BS-<repo> session into a tab in BS-PM-<project>
//	bsq dash                           Live agent & /swarm dashboard + Blinkt! driver
//	bsq prs [OWNER/REPO...]            Clickable OSC 8 GitHub PR board
//	bsq issues [OWNER/REPO...]         Priority-sorted OSC 8 GitHub Issues board
//	bsq summary [N] [flags]            Executive summary of Shipped, In Flight, and Up Next
//	bsq stats [flags]                  Delivery, Critic quality, code quality, and token rollups
//	bsq tests [WORKDIR]                Auto-updating project test dashboard
//	bsq review [flags] [-- CMD...]     Toggle minimisable floating review layer
//	bsq clip [flags]                   Save, copy, or open unwrapped command snippet drawer
//	bsq mq <subcommand> [flags]        Serialised & bisecting CTO merge queue
//	bsq ledger <subcommand> [flags]    Inspect, tail, compact, or replay the run ledger
//	bsq grant <subcommand> [flags]     Initialise, issue, verify, or show signed worktree grants
//	bsq spec <subcommand> [flags]      Initialise, check, show, or verify-diff pre-build spec contracts
//	bsq web <subcommand> [flags]       Loopback web console, Web Push, and OS daemon
//	bsq hook <working|stop>            OSC 7501 & Blinkt! lifecycle hook
//	bsq ls [--project <X>]             List active BS-* (and legacy FD-*) Rex sessions
//	bsq fleet <status|dash|send>       Cross-host BorderSquirrel fleet overview & messaging
//	bsq gh <args...>                   Run GitHub CLI with GitHub App token injection (falls back to gh auth)
//	bsq git-credential <op>            Git credential helper backed by GitHub App auth (get, store, erase)
//	bsq install [--backend agy|claude] Register hooks, CoS rules, and Rex skill
//	bsq upgrade [--check]              Upgrade bsq (and flightdeck symlink) to the latest GitHub release
//	bsq doctor [--backend agy|claude]  Verify local or remote BorderSquirrel environment & hooks
//	bsq retro [--backend agy|claude]   Post-run /swarm or Agent Teams telemetry report
//	bsq version                        Print the bsq version
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
	"github.com/gofastercloud/bordersquirrel/internal/runtime"
)

func formatVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		v = "dev"
	}
	return "bsq " + v
}

func usage() {
	fmt.Fprintln(os.Stderr, `Usage: bsq <subcommand> [flags] (compatibility symlink: flightdeck)

Subcommands:
  up       Launch the 4-pane BS-<repo> Rex workspace (or add tab to live BS-PM-<project>; 4-pane BS-PM-<project> with --pm; headless ACP with --runtime headless --backend acp)
  down     Cleanly shut down a running project (BS-PM-<X> + member tabs + standalone sessions) or single session (--project <X>, --session <S>, --dry-run, --force)
  acp      Execute a headless ACP v1 prompt session (--prompt "...", --workdir, --model, --env-file)
  promote  Convert a live BS-<repo> (or legacy FD-<repo>) session into a tab inside BS-PM-<project> (--project <X>, --session <S>, --yolo)
  dash     Run the live Go agent & /swarm dashboard (and optional Blinkt! driver)
  prs      Run the clickable OSC 8 GitHub Pull Request dashboard (--project <X> to aggregate)
  issues   Run the priority-sorted OSC 8 GitHub Issues dashboard (--project <X>, --all-repos)
  summary  Show executive summary of Shipped, In Flight, and Up Next ([N], --project <X>, --repo, --json)
  stats    Show delivery, Critic quality, code quality, and token rollups (--scope, --project, --repo, --since, --json)
  tests    Run the auto-updating project test dashboard
  lsp      Navigate code via LSP (def, refs, hover, syms, status)
  repomap  Generate deterministic AST/symbol repository map (--budget, --lang, --prefix, --json)
  eval     Run deterministic 5-task golden benchmark harness (--json, --baseline, --save, --task)
  lint     Run pluggable language and org/repo linters (--workdir, --org-pack, --changed-only, --skip-builtin, --json)
  review   Toggle, show, minimise, or close a floating review layer (pr, git, retro, builder, critic, mq, custom)
  reset    Cleanly replace a single BorderSquirrel pane in-place (orchestrator|agents|fleet|prs|issues|tests)
  clip     Save, copy, or open an unwrapped command snippet drawer (--set, --copy, --last-response, --drawer, --close, --host)
  mq       Manage the serialised & bisecting CTO merge queue (enqueue, status, run, eject, pause, resume)
  verify-and-land  Run Critic bounce loop, MQ verify, CI check, and landing for a PR (<PR#>)
  ledger   Inspect, tail, compact, or replay the crash-durable run ledger (tail, snapshot, compact, replay)
  grant    Manage HMAC-signed worktree grants for PreToolUse enforcement (init-key, issue, verify, show)
  spec     Manage pre-build spec contracts (init, check, show, verify-diff)
  web      Run or manage the loopback Tailscale web console and daemon (serve, status, init, daemon)
  watch    Proactively monitor GitHub PRs/checks/issues and dispatch isolated workers (daemon print|install|uninstall)
  orders   List or run declarative recurring maintenance orders (list, run, daemon, history)
  acorn    Manage and verify Acorn domain cartridges (list, show, check, install, remove, verify)
  standards  Analyse, initialise, and inspect coding and publishing standards (init, analyze, show)
  backfill   Plan or run Acorn-guided governance document backfill (--acorn, --workdir, --org-pack, --session, --dry-run, --json)
  hook     Handle PreInvocation/UserPromptSubmit ("working") and Stop ("stop") hooks
  ls       List active BorderSquirrel Rex sessions (BS-* and legacy FD-*, --project <X>)
  fleet    Cross-host BorderSquirrel fleet status, live dashboard, and messaging (status, dash, send, post, read, board, retro)
  gh       Run GitHub CLI with GitHub App token injection (falls back to local gh auth)
  git-credential  Git credential helper backed by GitHub App auth (get, store, erase)
  install  Register BorderSquirrel hooks, CoS rules, and Rex skill (--backend agy|claude, default agy)
  upgrade  Upgrade bsq (and flightdeck symlink) to the latest GitHub release (--check to check only)
  doctor   Check binaries, auth, hooks/settings, rules, Rex skill, and Blinkt! (--backend agy|claude, --remote <host>)
  retro    Summarise recent /swarm or Agent Teams telemetry, errors, compactions, and role adherence (--backend agy|claude, --json, --jsonl)
  version  Print the bsq version (also --version, -v)`)
}

func termSizeFromEnv() (width, height int) {
	width = 80
	if v := os.Getenv("COLUMNS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 20 {
			width = n
		}
	}
	if v := os.Getenv("LINES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 20 {
			height = n
		}
	}
	return width, height
}

// Main runs the bsq / flightdeck CLI entrypoint and returns the process exit code.
func Main(argv []string, version string) int {
	if len(argv) < 2 {
		usage()
		return 2
	}

	sub := argv[1]
	args := argv[2:]

	switch sub {
	case "up":
		parsed, err := parseUpFlags(args, os.Getenv)
		if err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			fmt.Fprintf(os.Stderr, "bsq up: %v\n", err)
			return 1
		}
		if parsed.Backend == bsq.BackendACP || (parsed.RuntimeName == runtime.RuntimeHeadless && strings.TrimSpace(parsed.Prompt) != "") {
			return runHeadlessACP(context.Background(), headlessACPOptions{
				Session:             parsed.Session,
				Workdir:             parsed.Workdir,
				Model:               parsed.CosModel,
				ThoughtLevel:        parsed.ThoughtLevel,
				Prompt:              parsed.Prompt,
				ACPCommand:          parsed.ACPCmd,
				EnvFile:             parsed.EnvFile,
				GrantPath:           parsed.Grant,
				MaxParallelBuilders: parsed.MaxParallelBuilders,
				AuthMethodID:        parsed.AuthMethod,
				Timeout:             parsed.Timeout,
				AutoApprove:         parsed.AutoApprove || parsed.YOLO,
				UseHeadlessPTY:      parsed.RuntimeName == runtime.RuntimeHeadless,
				Getenv:              os.Getenv,
			}, os.Stdout, os.Stderr)
		}
		project, err := bsq.ResolveProject(parsed.Project, parsed.Workdir, os.Getenv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq up: %v\n", err)
			return 1
		}
		if err := bsq.RunUp(bsq.UpOptions{
			Session:             parsed.Session,
			Project:             project,
			Role:                bsq.LookupEnv(nil, "BSQ_ROLE"),
			PM:                  parsed.PM,
			Standalone:          parsed.Standalone,
			Force:               parsed.Force,
			Refresh:             parsed.Refresh,
			Member:              parsed.Member,
			BinaryVersion:       version,
			Workdir:             parsed.Workdir,
			Repos:               parsed.Repos,
			Backend:             parsed.Backend,
			MergePolicy:         parsed.MergePolicy,
			MaxParallelBuilders: parsed.MaxParallelBuilders,
			YOLO:                parsed.YOLO,
			CosModel:            parsed.CosModel,
			CtoModel:            parsed.CtoModel,
			WorkerModel:         parsed.WorkerModel,
			CriticModel:         parsed.CriticModel,
			TestCmd:             parsed.TestCmd,
			BlinktAddr:          parsed.BlinktAddr,
			OrgPackDir:          parsed.OrgPackDir,
			Acorn:               parsed.Acorn,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "bsq up: %v\n", err)
			return 1
		}

	case "down":
		return runDownCmd(args, os.Stdout, os.Stderr)

	case "acp":
		return runACPSubcommand(args, os.Stdout, os.Stderr)

	case "dash":
		fs := flag.NewFlagSet("dash", flag.ExitOnError)
		session := fs.String("session", bsq.ResolveSessionEnv(os.Getenv), "BorderSquirrel session label")
		projectFlag := fs.String("project", "", "project tag for JSON output (defaults to BSQ_PROJECT or bsq.env)")
		backendFlag := fs.String("backend", bsq.LookupEnv(nil, "BSQ_BACKEND"), "agent backend: agy or claude")
		brainDir := fs.String("brain", dash.DefaultBrainDir(), "Antigravity brain directory")
		claudeDir := fs.String("claude-dir", dash.DefaultClaudeDir(), "Claude Code config directory")
		workdir := fs.String("workdir", "", "working directory for Claude project lookup")
		lookback := fs.Duration("lookback", 60*time.Minute, "include conversations active within this duration")
		sinceNow := fs.Bool("since-now", false, "only track conversations active from startup onward")
		interval := fs.Duration("interval", 2*time.Second, "refresh interval")
		blinktOn := fs.Bool("blinkt", true, "drive local Blinkt! service if reachable")
		blinktAddr := fs.String("blinkt-addr", os.Getenv("BLINKT_ADDR"), "Blinkt control API address")
		quotaInterval := fs.Duration("quota-interval", 60*time.Second, "quota poll interval (0 to disable)")
		once := fs.Bool("once", false, "render once and exit")
		jsonOut := fs.Bool("json", false, "output snapshot as JSON (implies --once)")
		yoloFlag := fs.Bool("yolo", bsq.ResolveYOLOEnv(os.Getenv), "display YOLO mode badge in dashboard header")
		_ = fs.Parse(args)

		backend, err := bsq.ResolveBackend(*backendFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq dash: %v\n", err)
			return 1
		}

		resolvedWorkdir := *workdir
		if resolvedWorkdir == "" {
			resolvedWorkdir, _ = os.Getwd()
		}
		project, err := bsq.ResolveProject(*projectFlag, resolvedWorkdir, os.Getenv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq dash: %v\n", err)
			return 1
		}

		return runDash(dashOptions{
			session:       *session,
			project:       project,
			role:          bsq.LookupEnv(nil, "BSQ_ROLE"),
			backend:       backend,
			brainDir:      *brainDir,
			claudeDir:     *claudeDir,
			workdir:       resolvedWorkdir,
			lookback:      *lookback,
			sinceNow:      *sinceNow,
			interval:      *interval,
			blinktOn:      *blinktOn,
			blinktAddr:    *blinktAddr,
			quotaInterval: *quotaInterval,
			once:          *once || *jsonOut,
			json:          *jsonOut,
			yolo:          *yoloFlag,
		})

	case "prs":
		fs := flag.NewFlagSet("prs", flag.ExitOnError)
		once := fs.Bool("once", false, "render once and exit")
		interval := fs.Duration("interval", bsq.DefaultPRsPoll, "refresh interval")
		projectFlag := fs.String("project", "", "project tag to aggregate repos across all project sessions")
		var repoFlags stringSliceFlag
		fs.Var(&repoFlags, "repo", "GitHub repository in OWNER/REPO format (repeatable)")
		_ = fs.Parse(args)

		project := strings.TrimSpace(*projectFlag)
		if err := bsq.ValidateProjectName(project); err != nil {
			fmt.Fprintf(os.Stderr, "bsq prs: %v\n", err)
			return 1
		}

		explicit := append([]string(nil), repoFlags...)
		explicit = append(explicit, fs.Args()...)

		var resumeToken string
		var sigCh <-chan os.Signal
		if !*once {
			resumeToken = rexosc.ConsumeResumeToken()
			argv := bsq.BuildPRsResumeArgv(rexosc.ResolveExecutable(), *interval, explicit)
			_ = rexosc.EmitResume(os.Stdout, resumeToken, argv, absWorkingDir(""))
			var stop func()
			sigCh, stop = watchExitSignals()
			defer stop()
		}

		if project != "" {
			detect := func() []string {
				return bsq.DetectProjectRepos(project, explicit, bsq.FleetOptions{})
			}
			bsq.RunPRBoard(nil, detect, *interval, *once, os.Stdout, nil)
		} else {
			detect := func() []string { return bsq.DetectRepos(explicit) }
			bsq.RunPRBoard(detect(), detect, *interval, *once, os.Stdout, nil)
		}
		clearResumeOnInterrupt(sigCh, resumeToken)

	case "issues":
		fs := flag.NewFlagSet("issues", flag.ExitOnError)
		once := fs.Bool("once", false, "render once and exit")
		poll := fs.Duration("poll", 0, "refresh poll interval (defaults to BSQ_ISSUES_POLL or 90s)")
		limit := fs.Int64("limit", 0, "maximum open issues to fetch per repo (defaults to BSQ_ISSUES_LIMIT or 50)")
		projectFlag := fs.String("project", "", "project tag (defaults to current repo; combine with --all-repos to aggregate)")
		allRepos := fs.Bool("all-repos", false, "aggregate open issues across all repositories in --project")
		var repoFlags stringSliceFlag
		fs.Var(&repoFlags, "repo", "GitHub repository in OWNER/REPO format (repeatable)")
		_ = fs.Parse(args)

		project := strings.TrimSpace(*projectFlag)
		if err := bsq.ValidateProjectName(project); err != nil {
			fmt.Fprintf(os.Stderr, "bsq issues: %v\n", err)
			return 1
		}

		explicit := append([]string(nil), repoFlags...)
		explicit = append(explicit, fs.Args()...)

		workdir := absWorkingDir("")
		var explicitPoll *time.Duration
		if *poll > 0 {
			explicitPoll = poll
		}
		resolvedPoll := bsq.ResolveDurationConfig(explicitPoll, workdir, bsq.EnvIssuesPoll, bsq.DefaultIssuesPoll, false, os.Getenv)
		resolvedLimit := bsq.ResolveInt64Config(*limit, workdir, bsq.EnvIssuesLimit, bsq.DefaultIssuesLimit, os.Getenv)

		var resumeToken string
		var sigCh <-chan os.Signal
		if !*once {
			resumeToken = rexosc.ConsumeResumeToken()
			argv := bsq.BuildIssuesResumeArgv(rexosc.ResolveExecutable(), resolvedPoll, project, explicit, *allRepos)
			_ = rexosc.EmitResume(os.Stdout, resumeToken, argv, workdir)
			var stop func()
			sigCh, stop = watchExitSignals()
			defer stop()
		}

		detect := func() []string {
			return bsq.ResolveIssuesRepos(project, explicit, *allRepos, bsq.FleetOptions{})
		}
		fetcher := bsq.DefaultIssueFetcherWithLimit(resolvedLimit)
		if len(explicit) > 0 && !*allRepos {
			bsq.RunIssuesBoard(explicit, detect, resolvedPoll, *once, os.Stdout, fetcher)
		} else {
			bsq.RunIssuesBoard(detect(), detect, resolvedPoll, *once, os.Stdout, fetcher)
		}
		clearResumeOnInterrupt(sigCh, resumeToken)

	case "tests":
		fs := flag.NewFlagSet("tests", flag.ExitOnError)
		once := fs.Bool("once", false, "run once and exit")
		workdirFlag := fs.String("workdir", "", "project working directory (defaults to positional arg or .)")
		cmdOverride := fs.String("cmd", bsq.LookupEnv(nil, "BSQ_TEST_CMD"), "override auto-detected test command")
		poll := fs.Duration("poll", 3*time.Second, "fingerprint poll interval")
		timeoutFlag := fs.Duration("timeout", 0, "max duration for a single test run (0 resolves via BSQ_TEST_TIMEOUT, bsq.env, or platform default)")
		_ = fs.Parse(args)

		workdir := strings.TrimSpace(*workdirFlag)
		if workdir == "" {
			if fs.NArg() > 0 {
				workdir = fs.Arg(0)
			} else {
				workdir = "."
			}
		}

		resolvedTimeout := *timeoutFlag
		if resolvedTimeout <= 0 {
			resolvedTimeout = bsq.DefaultTestTimeout(workdir)
		}

		var resumeToken string
		var sigCh <-chan os.Signal
		if !*once {
			resumeToken = rexosc.ConsumeResumeToken()
			absDir := absWorkingDir(workdir)
			argv := bsq.BuildTestsResumeArgv(rexosc.ResolveExecutable(), absDir, *cmdOverride, *poll, resolvedTimeout)
			_ = rexosc.EmitResume(os.Stdout, resumeToken, argv, absDir)
			var stop func()
			sigCh, stop = watchExitSignals()
			defer stop()
		}

		code := bsq.RunTestBoard(workdir, *cmdOverride, *poll, resolvedTimeout, *once, os.Stdout)
		clearResumeOnInterrupt(sigCh, resumeToken)
		return code

	case "critic":
		return runCriticCmd(args, os.Stdout, os.Stderr)

	case "review":
		fs := flag.NewFlagSet("review", flag.ExitOnError)
		session := fs.String("session", bsq.ResolveSessionEnv(os.Getenv), "target Rex session name or ID")
		mode := fs.String("mode", "", "review mode: pr, git, retro, builder, critic, mq, or custom")
		prNum := fs.Int("pr", 0, "PR number for pr mode")
		builder := fs.String("builder", "", "builder name for builder mode")
		minimize := fs.Bool("minimize", false, "minimise existing floating review layer")
		show := fs.Bool("show", false, "restore or open floating review layer")
		closeLayer := fs.Bool("close", false, "close existing floating review layer")
		replace := fs.Bool("replace", false, "replace existing floating review layer")
		orgPackFlag := fs.String("org-pack", "", "optional read-only organisation pack directory (defaults to BSQ_ORG_PACK_DIR)")
		acornFlag := fs.String("acorn", "", "optional Acorn domain cartridge name (defaults to BSQ_ACORN)")
		backendFlag := fs.String("backend", bsq.LookupEnv(nil, "BSQ_BACKEND"), "agent backend for retro mode: agy or claude")
		recordVerdictFlag := fs.String("record-verdict", "", "record a critic verdict (PASS or FAIL) for --pr and exit")
		bouncesFlag := fs.Int("bounces", 0, "prior FAIL bounce rounds for --record-verdict")
		summaryFlag := fs.String("summary", "", "summary for --record-verdict")
		modelFlag := fs.String("model", "", "critic model for --record-verdict")
		_ = fs.Parse(args)
		if strings.TrimSpace(*recordVerdictFlag) != "" {
			recArgs := []string{"record", "--pr", fmt.Sprintf("%d", *prNum), "--verdict", *recordVerdictFlag, "--bounces", fmt.Sprintf("%d", *bouncesFlag)}
			if strings.TrimSpace(*summaryFlag) != "" {
				recArgs = append(recArgs, "--summary", *summaryFlag)
			}
			if strings.TrimSpace(*modelFlag) != "" {
				recArgs = append(recArgs, "--model", *modelFlag)
			}
			return runCriticCmd(recArgs, os.Stdout, os.Stderr)
		}
		if v := strings.TrimSpace(*orgPackFlag); v != "" {
			_ = os.Setenv(bsq.EnvOrgPackDir, v)
		}
		if v := strings.TrimSpace(*acornFlag); v != "" {
			_ = os.Setenv(bsq.EnvAcorn, v)
		}

		actionCount := 0
		action := bsq.ReviewToggle
		if *minimize {
			action = bsq.ReviewMinimize
			actionCount++
		}
		if *show {
			action = bsq.ReviewShow
			actionCount++
		}
		if *closeLayer {
			action = bsq.ReviewClose
			actionCount++
		}
		if actionCount > 1 {
			fmt.Fprintln(os.Stderr, "bsq review: --minimize, --show, and --close are mutually exclusive")
			return 2
		}

		backend, err := bsq.ResolveBackend(*backendFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq review: %v\n", err)
			return 1
		}

		msg, err := bsq.RunReview(bsq.ReviewOptions{
			Session:   *session,
			Backend:   backend,
			Mode:      bsq.ReviewMode(*mode),
			PRNumber:  *prNum,
			Builder:   *builder,
			CustomCmd: fs.Args(),
			Action:    action,
			Replace:   *replace,
			Acorn:     strings.TrimSpace(*acornFlag),
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq review: %v\n", err)
			return 1
		}
		fmt.Println(msg)

	case "clip":
		fs := flag.NewFlagSet("clip", flag.ExitOnError)
		session := fs.String("session", bsq.ResolveSessionEnv(os.Getenv), "target session name (defaults to BSQ_SESSION or \"default\")")
		windowFlag := fs.String("window", "", "target Rex window ID or label for multi-window project sessions")
		hostFlag := fs.String("host", "", "target Rex host for remote snippet/transcript operations")
		setVal := fs.String("set", "", "save unwrapped command snippet (or \"-\" to read from stdin)")
		copyFlag := fs.Bool("copy", false, "copy saved snippet to system clipboard")
		lastResponseFlag := fs.Bool("last-response", false, "copy the most recent orchestrator assistant response to clipboard")
		workdirFlag := fs.String("workdir", "", "working directory for transcript discovery (defaults to current directory)")
		backendFlag := fs.String("backend", bsq.LookupEnv(nil, "BSQ_BACKEND"), "agent backend for --last-response: auto, agy, or claude")
		stdoutFlag := fs.Bool("stdout", false, "print --last-response text to stdout instead of copying to clipboard")
		viewFlag := fs.Bool("view", false, "run interactive snippet viewer")
		drawerFlag := fs.Bool("drawer", false, "open or toggle floating snippet drawer (default)")
		closeFlag := fs.Bool("close", false, "close existing floating snippet drawer")
		_ = fs.Parse(args)

		setProvided := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "set" {
				setProvided = true
			}
		})

		actionCount := 0
		action := bsq.ClipDrawer
		if setProvided {
			action = bsq.ClipSet
			actionCount++
		}
		if *copyFlag {
			action = bsq.ClipCopy
			actionCount++
		}
		if *lastResponseFlag {
			action = bsq.ClipLastResponse
			actionCount++
		}
		if *viewFlag && !*lastResponseFlag {
			action = bsq.ClipView
			actionCount++
		}
		if *drawerFlag {
			action = bsq.ClipDrawer
			actionCount++
		}
		if *closeFlag {
			action = bsq.ClipClose
			actionCount++
		}
		if actionCount > 1 {
			fmt.Fprintln(os.Stderr, "bsq clip: --set, --copy, --last-response, --view, --drawer, and --close are mutually exclusive")
			return 2
		}
		if *stdoutFlag && (!*lastResponseFlag || *viewFlag) {
			fmt.Fprintln(os.Stderr, "bsq clip: --stdout requires --last-response and cannot be combined with --view")
			return 2
		}

		msg, err := bsq.RunClip(bsq.ClipOptions{
			Session:  *session,
			Window:   strings.TrimSpace(*windowFlag),
			Host:     strings.TrimSpace(*hostFlag),
			Action:   action,
			SetValue: *setVal,
			Workdir:  *workdirFlag,
			Backend:  *backendFlag,
			Stdout:   *stdoutFlag,
			View:     *viewFlag,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq clip: %v\n", err)
			return 1
		}
		if msg != "" {
			fmt.Println(msg)
		}

	case "mq":
		return runMQCmd(args, os.Stdout, os.Stderr)

	case "verify-and-land":
		return runVerifyAndLandCmd(args, os.Stdout, os.Stderr)

	case "ledger":
		return runLedgerCmd(args, os.Stdout, os.Stderr)

	case "grant":
		return runGrantCmd(args, os.Stdout, os.Stderr)

	case "spec":
		return runSpecCmd(args, os.Stdout, os.Stderr)

	case "web":
		return runWebCmd(args, os.Stdout, os.Stderr)

	case "hook":
		event := "working"
		if len(args) > 0 {
			event = args[0]
		}
		bsq.RunHook(event, os.Stdin, os.Stdout, "/dev/tty", os.Getenv)

	case "reset":
		fs := flag.NewFlagSet("reset", flag.ExitOnError)
		sessionFlag := fs.String("session", bsq.ResolveSessionEnv(os.Getenv), "target Rex session name (defaults to BSQ_SESSION)")
		windowFlag := fs.String("window", "", "target Rex window ID or label for multi-window project sessions")
		_ = fs.Parse(args)
		block := "orchestrator"
		if fs.NArg() > 0 {
			block = fs.Arg(0)
		}
		if fs.NArg() > 1 {
			fmt.Fprintln(os.Stderr, "bsq reset: usage: bsq reset [--session <S>] [--window <W>] [orchestrator|agents|fleet|prs|issues|tests]")
			return 2
		}
		if err := bsq.RunReset(bsq.ResetOptions{
			Session: strings.TrimSpace(*sessionFlag),
			Window:  strings.TrimSpace(*windowFlag),
			Block:   block,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "bsq reset: %v\n", err)
			return 1
		}

	case "promote":
		fs := flag.NewFlagSet("promote", flag.ExitOnError)
		projectFlag := fs.String("project", "", "target project name (required)")
		sessionFlag := fs.String("session", "", "source BS-<repo> Rex session name (defaults to BSQ_SESSION or current repo)")
		workdirFlag := fs.String("workdir", "", "repository working directory for bsq.env (defaults to session workspace or current directory)")
		yoloFlag := fs.Bool("yolo", false, "enable YOLO mode when launching BS-PM-<project> (auto-inherited from source session if active)")
		_ = fs.Parse(args)

		msg, err := bsq.RunPromote(bsq.PromoteOptions{
			Project: strings.TrimSpace(*projectFlag),
			Session: strings.TrimSpace(*sessionFlag),
			Workdir: strings.TrimSpace(*workdirFlag),
			YOLO:    *yoloFlag,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq promote: %v\n", err)
			return 1
		}
		fmt.Println(msg)

	case "ls":
		fs := flag.NewFlagSet("ls", flag.ExitOnError)
		projectFlag := fs.String("project", "", "filter sessions by project tag")
		_ = fs.Parse(args)
		if err := bsq.RunListWithOptions(bsq.ListOptions{Project: strings.TrimSpace(*projectFlag)}); err != nil {
			fmt.Fprintf(os.Stderr, "bsq ls: %v\n", err)
			return 1
		}

	case "fleet":
		return runFleetCmd(args)

	case "install":
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		binPath := fs.String("bin", "", "path to bsq binary (defaults to ~/.local/bin/bsq)")
		backendFlag := fs.String("backend", bsq.LookupEnv(nil, "BSQ_BACKEND"), "agent backend: agy or claude")
		_ = fs.Parse(args)
		backend, err := bsq.ResolveBackend(*backendFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq install: %v\n", err)
			return 1
		}
		if err := bsq.RunInstallBackend(*binPath, backend); err != nil {
			fmt.Fprintf(os.Stderr, "bsq install: %v\n", err)
			return 1
		}

	case "upgrade":
		fs := flag.NewFlagSet("upgrade", flag.ExitOnError)
		checkFlag := fs.Bool("check", false, "check if a newer release is available without modifying the binary")
		backendFlag := fs.String("backend", bsq.LookupEnv(nil, "BSQ_BACKEND"), "agent backend to refresh hooks for: agy or claude")
		_ = fs.Parse(args)
		var backend bsq.Backend
		if strings.TrimSpace(*backendFlag) != "" {
			b, err := bsq.ResolveBackend(*backendFlag)
			if err != nil {
				fmt.Fprintf(os.Stderr, "bsq upgrade: %v\n", err)
				return 1
			}
			backend = b
		}
		if err := bsq.RunUpgrade(bsq.UpgradeOptions{
			CurrentVersion: version,
			CheckOnly:      *checkFlag,
			Backend:        backend,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "bsq upgrade: %v\n", err)
			return 1
		}

	case "doctor":
		return runDoctorCmd(args, os.Stdout, os.Stderr, nil)

	case "lint":
		return runLintCmd(args, os.Stdout, os.Stderr, nil)

	case "lsp":
		return runLSPCmd(args, os.Stdout, os.Stderr, nil)

	case "repomap":
		return runRepomapCmd(args, os.Stdout, os.Stderr, nil)

	case "eval":
		return runEvalCmd(args, version, os.Stdout, os.Stderr)

	case "summary":
		return runSummaryCmd(args, os.Stdout, os.Stderr, nil)

	case "stats":
		return runStatsCmd(args, os.Stdout, os.Stderr, nil)

	case "retro":
		return runRetroCmd(args, os.Stdout, os.Stderr)

	case "watch":
		return runWatchCmd(args, os.Stdout, os.Stderr)

	case "orders":
		return runOrdersCmd(args, os.Stdout, os.Stderr)

	case "acorn":
		return runAcornCmd(args, os.Stdout, os.Stderr)

	case "standards":
		return runStandardsCmd(args, os.Stdout, os.Stderr)

	case "backfill":
		return runBackfillSubcommand(args, os.Stdout, os.Stderr)

	case "gh":
		return runGHSubcommand(args, os.Stdin, os.Stdout, os.Stderr)

	case "git-credential":
		return runGitCredentialSubcommand(args, os.Stdin, os.Stdout, os.Stderr)

	case "version", "--version", "-v":
		fmt.Println(formatVersion(version))

	case "-h", "--help", "help":
		usage()

	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", sub)
		usage()
		return 2
	}
	return 0
}

type dashOptions struct {
	session       string
	project       string
	role          string
	backend       bsq.Backend
	brainDir      string
	claudeDir     string
	workdir       string
	lookback      time.Duration
	sinceNow      bool
	interval      time.Duration
	blinktOn      bool
	blinktAddr    string
	quotaInterval time.Duration
	once          bool
	json          bool
	yolo          bool
}

func runDash(opts dashOptions) int {
	if opts.json {
		opts.once = true
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var quotaPoller *dash.QuotaPoller
	if opts.backend != bsq.BackendClaude && opts.quotaInterval > 0 && !opts.json {
		quotaPoller = dash.NewQuotaPoller()
		quotaPoller.Interval = opts.quotaInterval
		if opts.once {
			quotaPoller.FetchOnce(ctx)
		} else {
			go quotaPoller.Start(ctx)
		}
	}

	var since time.Time
	if opts.sinceNow {
		since = time.Now().Add(-15 * time.Second)
	} else if opts.lookback > 0 {
		since = time.Now().Add(-opts.lookback)
	}

	var blinkt *dash.BlinktClient
	if opts.blinktOn && !opts.once {
		blinkt = dash.NewBlinktClient(opts.blinktAddr, opts.session)
		blinkt.Probe()
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	winchCh := make(chan os.Signal, 1)
	notifyResize(winchCh)
	defer signal.Stop(winchCh)

	var statusEmitter *dash.StatusEmitter
	var resumeToken string
	if !opts.once {
		resumeToken = rexosc.ConsumeResumeToken()
		argv := bsq.BuildDashResumeArgv(
			rexosc.ResolveExecutable(), opts.session, opts.backend,
			opts.brainDir, opts.claudeDir, opts.workdir,
			opts.lookback, opts.sinceNow, opts.interval,
			opts.blinktOn, opts.blinktAddr, opts.quotaInterval,
		)
		_ = rexosc.EmitResume(os.Stdout, resumeToken, argv, absWorkingDir(""))
		fmt.Print("\033[?1049h\033[?25l")
		defer fmt.Print("\033[?25h\033[?1049l")
		statusEmitter = dash.NewStatusEmitter(os.Stdout)
		defer statusEmitter.ClearAll()
	}
	defer func() {
		if blinkt != nil {
			blinkt.Clear()
		}
	}()

	prevWorkers := 0
	renderTick := func() int {
		now := time.Now()
		if !opts.sinceNow && opts.lookback > 0 {
			since = now.Add(-opts.lookback)
		}
		var snap dash.Snapshot
		if opts.backend == bsq.BackendClaude {
			snap = dash.ScanClaude(dash.ClaudeScanOptions{
				ClaudeDir: opts.claudeDir,
				Workdir:   opts.workdir,
				Since:     since,
				Now:       now,
			})
		} else {
			snap = dash.ScanBrain(dash.ScanOptions{
				BrainDir:      opts.brainDir,
				Session:       opts.session,
				Workdir:       opts.workdir,
				Role:          opts.role,
				StrictSession: strings.EqualFold(opts.role, "pm"),
				Since:         since,
				Now:           now,
			})
			if quotaPoller != nil {
				snap.Quota = quotaPoller.Snapshot()
			}
		}
		if strings.TrimSpace(opts.workdir) != "" {
			if wtCount, brCount, err := bsq.CountWorktreesAndBranches(opts.workdir); err == nil {
				snap.WorktreeCount = wtCount
				snap.LocalBranchCount = brCount
			}
		}

		if opts.json {
			data, err := dash.FormatJSON(snap, dash.JSONOptions{
				Session:   opts.session,
				Project:   opts.project,
				Role:      opts.role,
				Workspace: opts.workdir,
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "bsq dash: json: %v\n", err)
				return 1
			}
			fmt.Println(string(data))
			return 0
		}

		if blinkt != nil && blinkt.Reachable {
			blinkt.RenewBase(snap.ActiveWorkers)
			if snap.ActiveWorkers > prevWorkers {
				blinkt.TriggerEffect("wipe-right", "green", "worker-started")
			} else if snap.ActiveWorkers < prevWorkers {
				blinkt.TriggerEffect("wipe-left", "red", "worker-finished")
			}
			prevWorkers = snap.ActiveWorkers
		}

		w, h := termSize()
		out := dash.Render(snap, dash.RenderOptions{
			Session:          opts.session,
			Width:            w,
			Height:           h,
			BlinktActive:     blinkt != nil && blinkt.Reachable,
			YOLO:             opts.yolo,
			WorktreeCount:    snap.WorktreeCount,
			LocalBranchCount: snap.LocalBranchCount,
		})
		if !opts.once {
			fmt.Print("\033[H\033[2J")
		}
		fmt.Print(out)
		if statusEmitter != nil {
			statusEmitter.Emit(snap)
		}
		return 0
	}

	if code := renderTick(); code != 0 {
		return code
	}
	if opts.once {
		return 0
	}

	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()

	var exitCode atomic.Int32
	go func() {
		select {
		case sig := <-sigCh:
			if sig == syscall.SIGINT {
				_ = rexosc.EmitResumeClear(os.Stdout, resumeToken)
			}
			loopCancel()
		case <-loopCtx.Done():
		}
	}()

	immediateCh := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-winchCh:
				dash.NotifyTrigger(immediateCh)
			}
		}
	}()

	pollInterval := opts.interval
	if pollInterval <= 0 {
		pollInterval = dash.DefaultPollInterval
	}
	reconcileInterval := dash.DefaultReconcileInterval
	if pollInterval > reconcileInterval {
		reconcileInterval = pollInterval
	}

	eventClient := bsq.NewRexEventClient(bsq.RexEventClientOptions{
		Session:           opts.session,
		All:               opts.session == "",
		ReconcileInterval: -1,
	})
	evCh, unsub := eventClient.Subscribe()
	defer unsub()
	go func() {
		_ = eventClient.Run(loopCtx)
	}()

	eventTrigger := make(chan struct{}, 1)
	go func() {
		defer close(eventTrigger)
		streamHealthy := false
		fallbackTicker := time.NewTicker(pollInterval)
		defer fallbackTicker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case ev, ok := <-evCh:
				if !ok {
					return
				}
				if ev.Kind == bsq.RexEventStreamError {
					streamHealthy = false
				} else {
					streamHealthy = true
					dash.NotifyTrigger(eventTrigger)
				}
			case <-fallbackTicker.C:
				if !streamHealthy {
					dash.NotifyTrigger(eventTrigger)
				}
			}
		}
	}()

	errDashExit := errors.New("dash render exit")
	_ = dash.RunRefreshLoop(loopCtx, dash.RefreshLoopOptions{
		PollInterval:      pollInterval,
		ReconcileInterval: reconcileInterval,
		EventTrigger:      eventTrigger,
		ImmediateTrigger:  immediateCh,
		SkipInitial:       true,
	}, func(context.Context) error {
		if code := renderTick(); code != 0 {
			exitCode.Store(int32(code))
			return errDashExit
		}
		return nil
	})
	return int(exitCode.Load())
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }

func (s *stringSliceFlag) Set(v string) error {
	if v = strings.TrimSpace(v); v != "" {
		*s = append(*s, v)
	}
	return nil
}

func absWorkingDir(dir string) string {
	if dir == "" {
		cwd, err := os.Getwd()
		if err == nil && filepath.IsAbs(cwd) {
			return cwd
		}
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err == nil && filepath.IsAbs(abs) {
		return abs
	}
	return ""
}

func watchExitSignals() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	return ch, func() { signal.Stop(ch) }
}

func clearResumeOnInterrupt(sigCh <-chan os.Signal, token string) {
	if sigCh == nil || token == "" {
		return
	}
	select {
	case sig := <-sigCh:
		if sig == syscall.SIGINT {
			_ = rexosc.EmitResumeClear(os.Stdout, token)
		}
	default:
	}
}

func fleetUsage() {
	fmt.Fprintln(os.Stderr, `Usage: bsq fleet <subcommand> [flags]

Subcommands:
  status  Show cross-host fleet sessions (--project <X>, --json, --local-only, --verbose)
  dash    Live 1-row-per-session fleet dashboard (--project <X>, --backend <agy|claude>, --interval 15s, --quota-interval 60s, --once, --local-only)
  send    Send a message to a session via the Fleet Board (--project <X>, --host <H>, --direct, --wake|--no-wake <session> <message...>)
  post    Post a message to the project Fleet Board (--project <X>, --to <session|@all> <message...>)
  read    Read messages from the project Fleet Board (--project <X>, --since <N>, --unread, --mark-read, --json)
  board   Show or toggle the PM <-> CoS Fleet Board (--project <X>, --drawer, --close, --limit N, --view, --ingest-json <path|->)
  retro   Aggregate cross-project retro across all sessions (--project <X>, --last N, --json, --local-only, --verbose)
  rollout Warn-first rolling upgrade across active local and remote projects (--target, --projects, --remote, --timeout, --dry-run, --yes, --json)`)
}

type fleetCmdDeps struct {
	discover     func(bsq.FleetOptions) bsq.FleetReport
	fleetSend    func(bsq.FleetSendOptions) error
	readUnread   func(project, session string, markRead bool) ([]bsq.FleetBoardMessage, error)
	readMessages func(project string, sinceSeq int64, toFilter string) ([]bsq.FleetBoardMessage, error)
	runBoard     func(bsq.FleetBoardOptions) error
	getenv       func(string) string
}

func runFleetCmd(args []string) int {
	return runFleetCmdWithDeps(args, os.Stdin, os.Stdout, os.Stderr, fleetCmdDeps{})
}

func runFleetCmdWithDeps(args []string, stdin io.Reader, stdout, stderr io.Writer, deps fleetCmdDeps) int {
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if deps.discover == nil {
		deps.discover = bsq.DiscoverFleet
	}
	if deps.fleetSend == nil {
		deps.fleetSend = bsq.FleetSend
	}
	if deps.readUnread == nil {
		deps.readUnread = bsq.ReadUnreadFleetMessages
	}
	if deps.readMessages == nil {
		deps.readMessages = bsq.ReadFleetMessages
	}
	if deps.runBoard == nil {
		deps.runBoard = bsq.RunFleetBoard
	}
	if deps.getenv == nil {
		deps.getenv = os.Getenv
	}
	if len(args) == 0 {
		fleetUsage()
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "status":
		fs := flag.NewFlagSet("fleet status", flag.ContinueOnError)
		fs.SetOutput(stderr)
		projectFlag := fs.String("project", "", "filter by project tag (defaults to BSQ_PROJECT or bsq.env)")
		jsonOut := fs.Bool("json", false, "output FleetReport as JSON")
		localOnly := fs.Bool("local-only", false, "skip remote Rex hosts")
		verbose := fs.Bool("verbose", false, "show test failure context and age in TESTS column")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		project, err := bsq.ResolveProject(*projectFlag, ".", deps.getenv)
		if err != nil {
			fmt.Fprintf(stderr, "bsq fleet status: %v\n", err)
			return 1
		}
		report := deps.discover(bsq.FleetOptions{
			Project:   project,
			LocalOnly: *localOnly,
		})
		if err := report.LocalError(); err != nil {
			fmt.Fprintf(stderr, "bsq fleet status: %v\n", err)
			return 1
		}
		if *jsonOut {
			data, err := json.MarshalIndent(report, "", "  ")
			if err != nil {
				fmt.Fprintf(stderr, "bsq fleet status: %v\n", err)
				return 1
			}
			fmt.Fprintln(stdout, string(data))
			return 0
		}
		var rlReset time.Time
		if st, blocked := bsq.CurrentGHRateLimitStatus(""); blocked {
			rlReset = st.ResetAt
		}
		fmt.Fprint(stdout, bsq.RenderFleetStatusWithOptions(report, bsq.FleetStatusRenderOptions{
			Verbose:          *verbose,
			Workdir:          ".",
			RateLimitResetAt: rlReset,
		}))

	case "rollout":
		return runFleetRolloutCmd(rest, stdin, stdout, stderr, fleetRolloutDeps{getenv: deps.getenv})

	case "retro":
		fs := flag.NewFlagSet("fleet retro", flag.ExitOnError)
		projectFlag := fs.String("project", "", "required project tag (defaults to BSQ_PROJECT or bsq.env)")
		lastFlag := fs.Int("last", 3, "number of recent swarms per session to include")
		jsonOut := fs.Bool("json", false, "output FleetRetroReport as JSON")
		localOnly := fs.Bool("local-only", false, "skip remote Rex hosts")
		verbose := fs.Bool("verbose", false, "include informational sections (e.g. read-only inherited workers)")
		_ = fs.Parse(rest)

		project, err := bsq.ResolveProject(*projectFlag, ".", os.Getenv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq fleet retro: %v\n", err)
			return 1
		}
		if project == "" {
			fmt.Fprintln(os.Stderr, "bsq fleet retro: project is required (--project, BSQ_PROJECT, or bsq.env)")
			return 1
		}
		report, err := bsq.CollectFleetRetro(bsq.FleetRetroOptions{
			Project:   project,
			Last:      *lastFlag,
			LocalOnly: *localOnly,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq fleet retro: %v\n", err)
			return 1
		}
		if *jsonOut {
			data, err := json.MarshalIndent(report, "", "  ")
			if err != nil {
				fmt.Fprintf(os.Stderr, "bsq fleet retro: %v\n", err)
				return 1
			}
			fmt.Println(string(data))
			return 0
		}
		fmt.Print(bsq.RenderFleetRetroWithOptions(report, bsq.FleetRetroRenderOptions{Verbose: *verbose}))

	case "acp":
		return runACPSubcommand(args, os.Stdout, os.Stderr)

	case "dash":
		fs := flag.NewFlagSet("fleet dash", flag.ExitOnError)
		projectFlag := fs.String("project", "", "filter by project tag (defaults to BSQ_PROJECT or bsq.env)")
		backendFlag := fs.String("backend", bsq.LookupEnv(nil, "BSQ_BACKEND"), "agent backend (agy or claude)")
		interval := fs.Duration("interval", bsq.DefaultFleetDashInterval, "refresh interval")
		quotaInterval := fs.Duration("quota-interval", 60*time.Second, "quota poll interval (0 to disable)")
		once := fs.Bool("once", false, "render once and exit")
		localOnly := fs.Bool("local-only", false, "skip remote Rex hosts")
		_ = fs.Parse(rest)

		project, err := bsq.ResolveProject(*projectFlag, ".", os.Getenv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq fleet dash: %v\n", err)
			return 1
		}
		backend, err := bsq.ResolveBackend(*backendFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq fleet dash: %v\n", err)
			return 1
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var quotaPoller *dash.QuotaPoller
		if backend != bsq.BackendClaude && *quotaInterval > 0 {
			quotaPoller = dash.NewQuotaPoller()
			quotaPoller.Interval = *quotaInterval
			if *once {
				quotaPoller.FetchOnce(ctx)
			} else {
				go quotaPoller.Start(ctx)
			}
		}

		if !*once {
			fmt.Print("\033[?1049h\033[?25l")
			defer fmt.Print("\033[?25h\033[?1049l")
		}

		var lastSweep time.Time
		renderOnce := func() {
			report := bsq.DiscoverFleet(bsq.FleetOptions{
				Project:   project,
				LocalOnly: *localOnly,
			})
			if !*once && time.Since(lastSweep) >= 60*time.Second {
				lastSweep = time.Now()
				if sweepRes, sweepErr := bsq.SweepUnreadHighSignalWakes(bsq.FleetWakeSweepOptions{
					Project:   project,
					LocalOnly: *localOnly,
					Report:    &report,
				}); sweepErr != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("wake sweep: %v", sweepErr))
				} else if len(sweepRes.Errors) > 0 {
					report.Warnings = append(report.Warnings, fmt.Sprintf("wake sweep: %s", strings.Join(sweepRes.Errors, "; ")))
				}
			}
			w, _ := termSize()
			var quota *dash.QuotaSnapshot
			if quotaPoller != nil {
				quota = quotaPoller.Snapshot()
			}
			var rlReset time.Time
			if st, blocked := bsq.CurrentGHRateLimitStatus(""); blocked {
				rlReset = st.ResetAt
			}
			out := bsq.RenderFleetDashWithOptions(report, bsq.FleetDashRenderOptions{
				Width:            w,
				Backend:          backend,
				Quota:            quota,
				Workdir:          ".",
				RateLimitResetAt: rlReset,
			})
			if !*once {
				fmt.Print("\033[H\033[2J")
			}
			fmt.Print(out)
		}

		if *once {
			_ = bsq.RunFleetDash(ctx, bsq.FleetDashOptions{
				Once: true,
				Render: func(context.Context) error {
					renderOnce()
					return nil
				},
			})
			return 0
		}

		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(sigCh)

		winchCh := make(chan os.Signal, 1)
		notifyResize(winchCh)
		defer signal.Stop(winchCh)

		loopCtx, loopCancel := context.WithCancel(ctx)
		defer loopCancel()

		go func() {
			select {
			case <-sigCh:
				loopCancel()
			case <-loopCtx.Done():
			}
		}()

		immediateCh := make(chan struct{}, 1)
		go func() {
			for {
				select {
				case <-loopCtx.Done():
					return
				case <-winchCh:
					dash.NotifyTrigger(immediateCh)
				}
			}
		}()

		var hosts []string
		if *localOnly {
			hosts = []string{"local"}
		} else {
			hosts = ResolveWebRexEventHosts(loopCtx, WebRexEventHubOptions{
				Project:  project,
				Discover: bsq.DiscoverFleet,
			})
		}
		hub := bsq.NewRexEventHub(bsq.RexEventClientOptions{
			All:               true,
			ReconcileInterval: -1,
		})
		for _, h := range hosts {
			hub.AddHost(h)
		}

		_ = bsq.RunFleetDash(loopCtx, bsq.FleetDashOptions{
			Interval:         *interval,
			EventHub:         hub,
			ImmediateTrigger: immediateCh,
			Render: func(context.Context) error {
				renderOnce()
				return nil
			},
		})
		return 0

	case "send":
		fs := flag.NewFlagSet("fleet send", flag.ContinueOnError)
		fs.SetOutput(stderr)
		projectFlag := fs.String("project", "", "required project tag (defaults to BSQ_PROJECT or bsq.env)")
		hostFlag := fs.String("host", "", "disambiguate target Rex host")
		directFlag := fs.Bool("direct", false, "inject directly into the target orchestrator terminal instead of the Fleet Board")
		wakeFlag := fs.Bool("wake", false, "post to Fleet Board and force wake-up injection even if working or non-dispatch")
		noWakeFlag := fs.Bool("no-wake", false, "post to Fleet Board only without auto-waking idle or waiting sessions")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		if *wakeFlag && *noWakeFlag {
			fmt.Fprintln(stderr, "bsq fleet send: --wake and --no-wake are mutually exclusive")
			return 2
		}
		if *directFlag && (*wakeFlag || *noWakeFlag) {
			fmt.Fprintln(stderr, "bsq fleet send: --direct cannot be combined with --wake or --no-wake")
			return 2
		}

		pos := fs.Args()
		if len(pos) < 2 {
			fmt.Fprintln(stderr, "Usage: bsq fleet send [--project <X>] [--host <H>] [--direct] [--wake|--no-wake] <session> <message...>")
			return 2
		}
		project, err := bsq.ResolveProject(*projectFlag, ".", deps.getenv)
		if err != nil {
			fmt.Fprintf(stderr, "bsq fleet send: %v\n", err)
			return 1
		}
		targetSession := pos[0]
		message := strings.Join(pos[1:], " ")
		if err := deps.fleetSend(bsq.FleetSendOptions{
			Project:     project,
			Host:        strings.TrimSpace(*hostFlag),
			Session:     targetSession,
			Message:     message,
			Direct:      *directFlag,
			ForceWake:   *wakeFlag,
			DisableWake: *noWakeFlag,
			Workdir:     ".",
			Getenv:      deps.getenv,
		}); err != nil {
			fmt.Fprintf(stderr, "bsq fleet send: %v\n", err)
			return 1
		}

	case "post":
		fs := flag.NewFlagSet("fleet post", flag.ExitOnError)
		projectFlag := fs.String("project", "", "required project tag (defaults to BSQ_PROJECT or bsq.env)")
		toFlag := fs.String("to", "@all", "target session name or @all")
		_ = fs.Parse(rest)

		pos := fs.Args()
		if len(pos) < 1 {
			fmt.Fprintln(os.Stderr, "Usage: bsq fleet post [--project <X>] [--to <session|@all>] <message...>")
			return 2
		}
		project, err := bsq.ResolveProject(*projectFlag, ".", os.Getenv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq fleet post: %v\n", err)
			return 1
		}
		if project == "" {
			fmt.Fprintln(os.Stderr, "bsq fleet post: project is required (--project, BSQ_PROJECT, or bsq.env)")
			return 1
		}
		from := bsq.ResolveSessionEnv(os.Getenv)
		if from == "" {
			from = "unknown"
		}
		message := strings.Join(pos, " ")
		msg, err := bsq.AppendFleetMessage(project, from, *toFlag, message)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bsq fleet post: %v\n", err)
			return 1
		}
		fmt.Printf("Posted #%d to %s board (%s -> %s).\n", msg.Seq, msg.Project, msg.From, msg.To)

	case "read":
		fs := flag.NewFlagSet("fleet read", flag.ContinueOnError)
		fs.SetOutput(stderr)
		projectFlag := fs.String("project", "", "required project tag (defaults to BSQ_PROJECT or bsq.env)")
		sinceFlag := fs.Int64("since", 0, "return messages with seq > N")
		unreadFlag := fs.Bool("unread", false, "return only unread messages for BSQ_SESSION (or @all)")
		markReadFlag := fs.Bool("mark-read", false, "advance the per-session read cursor when --unread is set")
		jsonOut := fs.Bool("json", false, "output messages as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		project, err := bsq.ResolveProject(*projectFlag, ".", deps.getenv)
		if err != nil {
			fmt.Fprintf(stderr, "bsq fleet read: %v\n", err)
			return 1
		}
		if project == "" {
			fmt.Fprintln(stderr, "bsq fleet read: project is required (--project, BSQ_PROJECT, or bsq.env)")
			return 1
		}
		var msgs []bsq.FleetBoardMessage
		if *unreadFlag {
			session := bsq.ResolveSessionEnv(deps.getenv)
			if session == "" {
				fmt.Fprintln(stderr, "bsq fleet read: --unread requires BSQ_SESSION")
				return 1
			}
			msgs, err = deps.readUnread(project, session, *markReadFlag)
		} else {
			msgs, err = deps.readMessages(project, *sinceFlag, "")
		}
		if err != nil {
			fmt.Fprintf(stderr, "bsq fleet read: %v\n", err)
			return 1
		}
		if *jsonOut {
			if msgs == nil {
				msgs = []bsq.FleetBoardMessage{}
			}
			data, err := json.MarshalIndent(msgs, "", "  ")
			if err != nil {
				fmt.Fprintf(stderr, "bsq fleet read: %v\n", err)
				return 1
			}
			fmt.Fprintln(stdout, string(data))
			return 0
		}
		w, _ := termSize()
		fmt.Fprint(stdout, bsq.RenderFleetBoard(project, msgs, w))

	case "board":
		return runFleetBoardCmdWith(rest, stdin, stdout, stderr, deps.runBoard)

	case "-h", "--help", "help":
		fleetUsage()

	default:
		fmt.Fprintf(os.Stderr, "unknown fleet subcommand %q\n", sub)
		fleetUsage()
		return 2
	}
	return 0
}

func runDoctorCmd(args []string, stdout, stderr io.Writer, remoteRunner bsq.RemoteDoctorRunner) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	backendFlag := fs.String("backend", bsq.LookupEnv(nil, "BSQ_BACKEND"), "agent backend: agy or claude")
	remoteFlag := fs.String("remote", "", "probe a remote Rex host instead of local environment")
	timeoutFlag := fs.Duration("timeout", 0, "Rex remote probe timeout (0 resolves via BSQ_REX_TIMEOUT)")
	skewFlag := fs.Duration("clock-skew-tolerance", 0, "allowable clock skew tolerance (0 resolves via BSQ_CLOCK_SKEW_TOLERANCE)")
	acornFlag := fs.String("acorn", "", "optional Acorn domain cartridge name (defaults to BSQ_ACORN)")
	orgPackFlag := fs.String("org-pack", "", "optional read-only organisation pack directory (defaults to BSQ_ORG_PACK_DIR)")
	projectFlag := fs.String("project", "", "optional project tag to check multi-repo visibility and issue sovereignty")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	project := strings.TrimSpace(*projectFlag)
	if err := bsq.ValidateProjectName(project); err != nil {
		fmt.Fprintf(stderr, "bsq doctor: %v\n", err)
		return 1
	}

	backend, err := bsq.ResolveBackend(*backendFlag)
	if err != nil {
		fmt.Fprintf(stderr, "bsq doctor: %v\n", err)
		return 1
	}

	if remote := strings.TrimSpace(*remoteFlag); remote != "" {
		var explicitTimeout *time.Duration
		if *timeoutFlag > 0 {
			d := *timeoutFlag
			explicitTimeout = &d
		}
		var explicitSkew *time.Duration
		if *skewFlag > 0 {
			d := *skewFlag
			explicitSkew = &d
		}
		rexTimeout := bsq.ResolveDurationConfig(explicitTimeout, ".", bsq.EnvRexTimeout, bsq.DefaultRexTimeout, false, os.Getenv)
		skewTol := bsq.ResolveDurationConfig(explicitSkew, ".", bsq.EnvClockSkewTolerance, bsq.DefaultClockSkewTolerance, true, os.Getenv)
		results := bsq.RunRemoteDoctor(bsq.RemoteDoctorOptions{
			Host:               remote,
			Backend:            backend,
			RexTimeout:         rexTimeout,
			ClockSkewTolerance: skewTol,
			Runner:             remoteRunner,
		})
		fmt.Fprint(stdout, bsq.RenderDoctor(results))
		return bsq.DoctorExitCode(results)
	}

	results := bsq.RunDoctor(bsq.DoctorOptions{
		Backend:    backend,
		BlinktAddr: os.Getenv("BLINKT_ADDR"),
		Acorn:      strings.TrimSpace(*acornFlag),
		OrgPackDir: strings.TrimSpace(*orgPackFlag),
		Project:    project,
	})
	fmt.Fprint(stdout, bsq.RenderDoctor(results))
	return bsq.DoctorExitCode(results)
}

func runRetroCmd(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	fs := flag.NewFlagSet("retro", flag.ContinueOnError)
	fs.SetOutput(stderr)
	backendFlag := fs.String("backend", bsq.LookupEnv(nil, "BSQ_BACKEND"), "agent backend: agy or claude")
	brainDir := fs.String("brain", dash.DefaultBrainDir(), "Antigravity brain directory")
	claudeDir := fs.String("claude-dir", dash.DefaultClaudeDir(), "Claude Code config directory")
	last := fs.Int("last", 1, "number of recent swarms to include")
	defaultCwd, _ := os.Getwd()
	cwd := fs.String("cwd", defaultCwd, "scope retro to swarms touching this working directory")
	all := fs.Bool("all", false, "include swarms across all workspaces (disables --cwd scoping)")
	jsonOut := fs.Bool("json", false, "output RetroReport as JSON")
	jsonlOut := fs.Bool("jsonl", false, "output RetroReport as streaming JSON Lines")
	verbose := fs.Bool("verbose", false, "include informational flags (e.g. inherit(ro))")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *jsonOut && *jsonlOut {
		fmt.Fprintln(stderr, "bsq retro: --json and --jsonl are mutually exclusive")
		return 2
	}

	backend, err := bsq.ResolveBackend(*backendFlag)
	if err != nil {
		fmt.Fprintf(stderr, "bsq retro: %v\n", err)
		return 1
	}
	retroOpts := bsq.RetroOptions{
		Workdir: *cwd,
		Last:    *last,
		All:     *all,
	}
	var swarms []bsq.RetroSwarm
	if backend == bsq.BackendClaude {
		swarms, err = bsq.CollectRetroClaudeWithOptions(*claudeDir, retroOpts)
	} else {
		swarms, err = bsq.CollectRetroWithOptions(*brainDir, retroOpts)
	}
	if err != nil {
		fmt.Fprintf(stderr, "bsq retro: %v\n", err)
		return 1
	}

	if *jsonOut || *jsonlOut {
		if swarms == nil {
			swarms = []bsq.RetroSwarm{}
		}
		workdir := *cwd
		if *all {
			workdir = ""
		}
		report := bsq.RetroReport{
			GeneratedAt: time.Now().UTC(),
			Backend:     string(backend),
			Workdir:     workdir,
			Swarms:      swarms,
		}
		if *jsonlOut {
			if err := bsq.FormatRetroJSONL(report, stdout); err != nil {
				fmt.Fprintf(stderr, "bsq retro: %v\n", err)
				return 1
			}
			return 0
		}
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "bsq retro: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(data))
		return 0
	}

	fmt.Fprint(stdout, bsq.RenderRetroWithOptions(swarms, bsq.RetroRenderOptions{Verbose: *verbose}))
	return 0
}

func runFleetBoardCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runFleetBoardCmdWith(args, stdin, stdout, stderr, bsq.RunFleetBoard)
}

func runFleetBoardCmdWith(args []string, stdin io.Reader, stdout, stderr io.Writer, runBoard func(bsq.FleetBoardOptions) error) int {
	if runBoard == nil {
		runBoard = bsq.RunFleetBoard
	}
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	fs := flag.NewFlagSet("fleet board", flag.ContinueOnError)
	fs.SetOutput(stderr)
	projectFlag := fs.String("project", "", "required project tag (defaults to BSQ_PROJECT or bsq.env)")
	drawerFlag := fs.Bool("drawer", false, "open or toggle the floating Rex Fleet Board drawer")
	closeFlag := fs.Bool("close", false, "close the floating Rex Fleet Board drawer")
	limitFlag := fs.Int("limit", 50, "maximum number of recent messages to display")
	viewFlag := fs.Bool("view", false, "run the interactive Fleet Board viewer")
	ingestJSONFlag := fs.String("ingest-json", "", "ingest a FleetBoardMessage JSON payload from <path> or '-' for stdin")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var in io.Reader
	ingestJSON := false
	if ingestPath := strings.TrimSpace(*ingestJSONFlag); ingestPath != "" {
		ingestJSON = true
		if ingestPath == "-" {
			in = stdin
		} else {
			f, err := os.Open(ingestPath)
			if err != nil {
				fmt.Fprintf(stderr, "bsq fleet board: open %s: %v\n", ingestPath, err)
				return 1
			}
			defer f.Close()
			in = f
		}
	}

	w, _ := termSize()
	if err := runBoard(bsq.FleetBoardOptions{
		Project:    *projectFlag,
		Limit:      *limitFlag,
		Width:      w,
		Drawer:     *drawerFlag,
		Close:      *closeFlag,
		View:       *viewFlag,
		IngestJSON: ingestJSON,
		In:         in,
		Out:        stdout,
	}); err != nil {
		fmt.Fprintf(stderr, "bsq fleet board: %v\n", err)
		return 1
	}
	return 0
}

type parsedUpFlags struct {
	Session             string
	Project             string
	PM                  bool
	Standalone          bool
	Force               bool
	Refresh             bool
	Member              string
	Backend             bsq.Backend
	RuntimeName         string
	Prompt              string
	ACPCmd              string
	EnvFile             string
	AuthMethod          string
	ThoughtLevel        string
	Grant               string
	MaxParallelBuilders int
	Timeout             time.Duration
	AutoApprove         bool
	MergePolicy         bsq.MergePolicy
	CosModel            string
	CtoModel            string
	WorkerModel         string
	CriticModel         string
	TestCmd             string
	BlinktAddr          string
	OrgPackDir          string
	Acorn               string
	YOLO                bool
	Workdir             string
	Repos               []string
}

func parseUpFlags(args []string, getenv func(string) string) (parsedUpFlags, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	session := fs.String("session", bsq.ResolveUpSessionEnv(getenv), "override Rex session name (default BS-PM-<project>, or BS-<repo> with --standalone)")
	projectFlag := fs.String("project", "", "project tag for fleet grouping (defaults to BSQ_PROJECT or bsq.env)")
	pmFlag := fs.Bool("pm", true, "launch Pure PM mode (BS-PM-<project> workspace + codified team tabs, zero coding agents)")
	standaloneFlag := fs.Bool("standalone", false, "create a standalone BS-<repo> session without a PM")
	forceFlag := fs.Bool("force", false, "proceed even if unreachable hosts prevent verifying single-PM uniqueness (never overrides an existing live PM)")
	refreshFlag := fs.Bool("refresh", false, "safely bounce non-agent TUI panes (fleet/prs/issues/agents/tests) without disrupting active orchestrator panes")
	memberFlag := fs.String("member", "", "summon a codified team roster member (including on_demand specialists) into BS-PM-<project>")
	backendFlag := fs.String("backend", bsq.LookupEnv(getenv, "BSQ_BACKEND"), "agent backend: agy, claude, or acp (auto-detected if unset)")
	runtimeFlag := fs.String("runtime", bsq.LookupEnv(getenv, bsq.EnvRuntime), "execution runtime driver: rex or headless (default rex)")
	promptFlag := fs.String("prompt", "", "prompt text when running --runtime headless --backend acp")
	acpCmdFlag := fs.String("acp-cmd", "", "override ACP subprocess command (defaults to BSQ_ACP_COMMAND or 'opencode acp')")
	envFileFlag := fs.String("env-file", "", "optional 0600 env file injected only into ACP subprocess env")
	authMethodFlag := fs.String("auth-method", "", "explicit ACP authenticate methodId (defaults to BSQ_ACP_AUTH_METHOD or auto gemini-api-key)")
	thoughtLevelFlag := fs.String("thought-level", "", "ACP thought level: low, medium, high, or xhigh (defaults to BSQ_ACP_THOUGHT_LEVEL)")
	grantFlag := fs.String("grant", "", "optional path to signed worktree-grant.json for headless ACP")
	maxParallelBuildersFlag := fs.Int("max-parallel-builders", 0, "maximum parallel builder workers (defaults to BSQ_MAX_PARALLEL_BUILDERS or 2)")
	timeoutFlag := fs.Duration("timeout", 0, "ACP execution timeout (defaults to BSQ_ACP_TIMEOUT or 5m)")
	autoApproveFlag := fs.Bool("auto-approve", false, "auto-approve in-scope ACP tool permissions")
	mergePolicyFlag := fs.String("merge-policy", bsq.LookupEnv(getenv, "BSQ_MERGE_POLICY"), "CTO PR merge policy: auto, ci-green, or human-approval")
	cosModel := fs.String("cos-model", "", "model for interactive Chief of Staff pane")
	ctoModel := fs.String("cto-model", "", "model for persistent CTO /swarm worker")
	workerModel := fs.String("worker-model", "", "default model for /swarm builder workers")
	criticModel := fs.String("critic-model", "", "default model for adversarial /swarm critic reviewers")
	testCmd := fs.String("test-cmd", bsq.LookupEnv(getenv, "BSQ_TEST_CMD"), "override auto-detected test command")
	blinktAddr := fs.String("blinkt-addr", getenv("BLINKT_ADDR"), "Blinkt control API address")
	orgPackFlag := fs.String("org-pack", "", "optional read-only organisation pack directory (defaults to BSQ_ORG_PACK_DIR)")
	acornFlag := fs.String("acorn", "", "optional Acorn domain cartridge name (defaults to BSQ_ACORN)")
	yoloFlag := fs.Bool("yolo", bsq.ResolveYOLOEnv(getenv), "enable YOLO mode (auto-approve, fast PRs, zero escalations; keeps destructive-git & secrets safety floor)")

	if err := fs.Parse(args); err != nil {
		return parsedUpFlags{}, err
	}

	explicit := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		explicit[f.Name] = true
	})

	rest := fs.Args()
	workdir := "."
	var repos []string
	if len(rest) > 0 {
		workdir = rest[0]
		repos = rest[1:]
	}

	member := strings.TrimSpace(*memberFlag)
	pmExplicit := explicit["pm"]
	standaloneExplicit := explicit["standalone"]

	if pmExplicit && *pmFlag && standaloneExplicit && *standaloneFlag {
		return parsedUpFlags{}, errors.New("cannot combine --pm=true and --standalone")
	}
	if member != "" {
		if *standaloneFlag {
			return parsedUpFlags{}, errors.New("cannot combine --member with --standalone")
		}
		if pmExplicit && !*pmFlag {
			return parsedUpFlags{}, errors.New("cannot combine --member with --pm=false")
		}
	}

	pm := *pmFlag
	standalone := *standaloneFlag
	if *standaloneFlag {
		pm = false
		standalone = true
	} else if pmExplicit && !*pmFlag {
		pm = false
		if !standaloneExplicit {
			standalone = true
		}
	} else if !pmExplicit && !standaloneExplicit && member == "" {
		if bsq.ResolveBoolConfig(nil, workdir, "BSQ_UP_STANDALONE", false, getenv) ||
			bsq.ResolveBoolConfig(nil, workdir, bsq.EnvUpStandalone, bsq.DefaultUpStandalone, getenv) {
			pm = false
			standalone = true
		}
	}

	var backend bsq.Backend
	if strings.TrimSpace(*backendFlag) != "" {
		var err error
		backend, err = bsq.ResolveBackend(*backendFlag)
		if err != nil {
			return parsedUpFlags{}, err
		}
	}
	mergePolicy, err := bsq.ResolveMergePolicy(*mergePolicyFlag)
	if err != nil {
		return parsedUpFlags{}, err
	}
	runtimeName, err := bsq.ResolveRuntime(*runtimeFlag, workdir, getenv)
	if err != nil {
		return parsedUpFlags{}, err
	}

	return parsedUpFlags{
		Session:             *session,
		Project:             *projectFlag,
		PM:                  pm,
		Standalone:          standalone,
		Force:               *forceFlag,
		Refresh:             *refreshFlag,
		Member:              member,
		Backend:             backend,
		RuntimeName:         runtimeName,
		Prompt:              *promptFlag,
		ACPCmd:              *acpCmdFlag,
		EnvFile:             *envFileFlag,
		AuthMethod:          *authMethodFlag,
		ThoughtLevel:        *thoughtLevelFlag,
		Grant:               *grantFlag,
		MaxParallelBuilders: *maxParallelBuildersFlag,
		Timeout:             *timeoutFlag,
		AutoApprove:         *autoApproveFlag,
		MergePolicy:         mergePolicy,
		CosModel:            *cosModel,
		CtoModel:            *ctoModel,
		WorkerModel:         *workerModel,
		CriticModel:         *criticModel,
		TestCmd:             *testCmd,
		BlinktAddr:          *blinktAddr,
		OrgPackDir:          strings.TrimSpace(*orgPackFlag),
		Acorn:               strings.TrimSpace(*acornFlag),
		YOLO:                *yoloFlag,
		Workdir:             workdir,
		Repos:               repos,
	}, nil
}
