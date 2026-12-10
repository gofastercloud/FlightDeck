package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

func mqUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: flightdeck mq <subcommand> [flags]

Subcommands:
  enqueue  Add a Critic-verified PR to the serialised merge queue
  status   Show merge queue state (--json, --workdir <dir>)
  run      Process the merge queue (--once, --workdir <dir>, --base <branch>, --policy <auto|ci-green|human-approval>, --session <S>)
  eject    Eject a PR from the merge queue (--pr <N> --reason "<msg>" [--conflict <f1,f2>])
  pause    Pause merge queue processing (--workdir <dir>)
  resume   Resume merge queue processing (--workdir <dir>)`)
}

func runMQCmd(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		mqUsage(stderr)
		return 2
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "enqueue":
		fs := flag.NewFlagSet("mq enqueue", flag.ContinueOnError)
		fs.SetOutput(stderr)
		prFlag := fs.Int("pr", 0, "GitHub PR number (required)")
		contractFlag := fs.String("contract", "", "optional path to AcceptanceContract JSON")
		priorityFlag := fs.Int("priority", 0, "queue priority (0, 1, or 2)")
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		branchFlag := fs.String("branch", "", "PR branch name (required)")
		headSHAFlag := fs.String("head-sha", "", "PR head commit SHA (defaults to branch tip)")
		taskFlag := fs.String("task", "", "task ID for Critic verdict lookup")
		builderFlag := fs.String("builder", "", "builder worker name")
		needsHumanFlag := fs.Bool("needs-human-approval", false, "mark PR as gated on human approval")
		skipCriticFlag := fs.Bool("skip-critic-check", false, "skip Critic verdict freshness check")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if *prFlag <= 0 {
			fmt.Fprintln(stderr, "flightdeck mq enqueue: --pr must be > 0")
			return 2
		}
		if *priorityFlag < 0 || *priorityFlag > 2 {
			fmt.Fprintln(stderr, "flightdeck mq enqueue: --priority must be 0, 1, or 2")
			return 2
		}

		taskID := strings.TrimSpace(*taskFlag)
		var baseRef string
		var ownedPaths []string
		if contractPath := strings.TrimSpace(*contractFlag); contractPath != "" {
			raw, err := os.ReadFile(contractPath)
			if err != nil {
				fmt.Fprintf(stderr, "flightdeck mq enqueue: read contract %s: %v\n", contractPath, err)
				return 1
			}
			var contract flightdeck.AcceptanceContract
			if err := json.Unmarshal(raw, &contract); err != nil {
				fmt.Fprintf(stderr, "flightdeck mq enqueue: parse contract %s: %v\n", contractPath, err)
				return 1
			}
			if taskID == "" {
				taskID = strings.TrimSpace(contract.TaskID)
			}
			baseRef = strings.TrimSpace(contract.BaseRef)
			ownedPaths = contract.OwnedPaths
		}

		item, err := flightdeck.EnqueueMQ(context.Background(), flightdeck.MQEnqueueOptions{
			Workdir:         strings.TrimSpace(*workdirFlag),
			PRNumber:        *prFlag,
			TaskID:          taskID,
			Branch:          strings.TrimSpace(*branchFlag),
			BuilderName:     strings.TrimSpace(*builderFlag),
			HeadSHA:         strings.TrimSpace(*headSHAFlag),
			BaseRef:         baseRef,
			OwnedPaths:      ownedPaths,
			NeedsHumanAppr:  *needsHumanFlag,
			Priority:        *priorityFlag,
			SkipCriticCheck: *skipCriticFlag,
			Session:         flightdeck.ResolveSessionEnv(os.Getenv),
			Getenv:          os.Getenv,
		})
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck mq enqueue: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Enqueued PR #%d (branch=%s task=%s prio=%d state=%s)\n",
			item.PRNumber, item.Branch, item.TaskID, item.Priority, item.State)
		return 0

	case "status":
		fs := flag.NewFlagSet("mq status", flag.ContinueOnError)
		fs.SetOutput(stderr)
		jsonOut := fs.Bool("json", false, "output merge queue store as JSON")
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		store, err := flightdeck.LoadMQStore(strings.TrimSpace(*workdirFlag))
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck mq status: %v\n", err)
			return 1
		}
		out, err := flightdeck.FormatMQStatus(store, *jsonOut)
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck mq status: %v\n", err)
			return 1
		}
		fmt.Fprint(stdout, out)
		return 0

	case "run":
		fs := flag.NewFlagSet("mq run", flag.ContinueOnError)
		fs.SetOutput(stderr)
		onceFlag := fs.Bool("once", false, "process one queue pass and exit")
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		baseFlag := fs.String("base", "", "override base branch (defaults to queue base or main)")
		policyFlag := fs.String("policy", "", "merge policy: auto, ci-green, or human-approval")
		sessionFlag := fs.String("session", flightdeck.ResolveSessionEnv(os.Getenv), "FlightDeck session name")
		skipCriticFlag := fs.Bool("skip-critic-check", false, "skip Critic verdict freshness check")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		var policy flightdeck.MergePolicy
		if rawPolicy := strings.TrimSpace(*policyFlag); rawPolicy != "" {
			resolved, err := flightdeck.ResolveMergePolicy(rawPolicy)
			if err != nil {
				fmt.Fprintf(stderr, "flightdeck mq run: %v\n", err)
				return 2
			}
			policy = resolved
		}

		res, err := flightdeck.RunMQ(context.Background(), flightdeck.MQRunOptions{
			Workdir: strings.TrimSpace(*workdirFlag),
			Config: flightdeck.MQConfig{
				BaseBranch:  strings.TrimSpace(*baseFlag),
				MergePolicy: policy,
			},
			Once:            *onceFlag,
			SkipCriticCheck: *skipCriticFlag,
			Session:         strings.TrimSpace(*sessionFlag),
			Getenv:          os.Getenv,
		})
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck mq run: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "MQ run complete: merged=%d ejected=%d parked=%d gated=%d batches=%d bisects=%d paused=%t\n",
			len(res.Merged), len(res.Ejected), len(res.Parked), len(res.Gated),
			res.BatchesRun, res.BisectCount, res.Paused)
		return 0

	case "eject":
		fs := flag.NewFlagSet("mq eject", flag.ContinueOnError)
		fs.SetOutput(stderr)
		prFlag := fs.Int("pr", 0, "GitHub PR number (required)")
		reasonFlag := fs.String("reason", "", "ejection reason (required)")
		conflictFlag := fs.String("conflict", "", "comma-separated list of conflicting files")
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if *prFlag <= 0 {
			fmt.Fprintln(stderr, "flightdeck mq eject: --pr must be > 0")
			return 2
		}
		reason := strings.TrimSpace(*reasonFlag)
		if reason == "" {
			fmt.Fprintln(stderr, "flightdeck mq eject: --reason is required")
			return 2
		}
		item, err := flightdeck.EjectMQ(strings.TrimSpace(*workdirFlag), *prFlag, reason, splitCSVList(*conflictFlag))
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck mq eject: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Ejected PR #%d (reason=%q)\n", item.PRNumber, item.EjectReason)
		return 0

	case "pause":
		fs := flag.NewFlagSet("mq pause", flag.ContinueOnError)
		fs.SetOutput(stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		store, err := flightdeck.PauseMQ(strings.TrimSpace(*workdirFlag))
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck mq pause: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Merge queue paused (base=%s items=%d)\n", store.BaseBranch, len(store.Items))
		return 0

	case "resume":
		fs := flag.NewFlagSet("mq resume", flag.ContinueOnError)
		fs.SetOutput(stderr)
		workdirFlag := fs.String("workdir", ".", "repository working directory")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		store, err := flightdeck.ResumeMQ(strings.TrimSpace(*workdirFlag))
		if err != nil {
			fmt.Fprintf(stderr, "flightdeck mq resume: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Merge queue resumed (base=%s items=%d)\n", store.BaseBranch, len(store.Items))
		return 0

	case "-h", "--help", "help":
		mqUsage(stderr)
		return 0

	default:
		fmt.Fprintf(stderr, "unknown mq subcommand %q\n", sub)
		mqUsage(stderr)
		return 2
	}
}

func splitCSVList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
