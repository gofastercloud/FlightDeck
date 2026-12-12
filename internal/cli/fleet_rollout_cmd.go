package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"github.com/gofastercloud/bordersquirrel/internal/session"
	"io"
	"os"
	"strings"
)

type fleetRolloutDeps struct {
	runRollout func(context.Context, fleet.FleetRolloutOptions) (fleet.FleetRolloutResult, error)
	isTTY      func(io.Reader) bool
	getenv     func(string) string
}

func runFleetRolloutCmd(args []string, stdin io.Reader, stdout, stderr io.Writer, deps fleetRolloutDeps) int {
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if deps.runRollout == nil {
		deps.runRollout = fleet.RunFleetRollout
	}
	if deps.isTTY == nil {
		deps.isTTY = defaultIsTTY
	}
	if deps.getenv == nil {
		deps.getenv = os.Getenv
	}

	fs := flag.NewFlagSet("fleet rollout", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetFlag := fs.String("target", "latest", "target bsq version/tag (e.g. latest, v1.3.0, or local)")
	projectsFlag := fs.String("projects", "", "comma-separated project filter or 'all' (default: all active)")
	remoteFlag := fs.String("remote", "", "comma-separated remote Rex host(s)")
	timeoutFlag := fs.Duration("timeout", fleet.DefaultRolloutTimeout, "straight-edge wait timeout for active builders")
	dryRun := fs.Bool("dry-run", false, "print deterministic rollout plan without mutating sessions or binaries")
	yes := fs.Bool("yes", false, "confirm rollout without interactive prompt")
	jsonOut := fs.Bool("json", false, "output FleetRolloutResult as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *timeoutFlag <= 0 {
		fmt.Fprintln(stderr, "bsq fleet rollout: --timeout must be positive")
		return 2
	}

	if !*dryRun && !*yes {
		if !deps.isTTY(stdin) {
			fmt.Fprintln(stderr, "bsq fleet rollout: confirmation required in non-interactive mode (pass --yes or --dry-run)")
			return 1
		}
		fmt.Fprintf(stderr, "Proceed with bsq fleet rollout (target=%s)? [y/N]: ", strings.TrimSpace(*targetFlag))
		reader := bufio.NewReader(stdin)
		line, _ := reader.ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			fmt.Fprintln(stderr, "bsq fleet rollout: aborted")
			return 1
		}
	}

	opts := fleet.FleetRolloutOptions{
		Target:   strings.TrimSpace(*targetFlag),
		Projects: fleet.ParseCSVList(*projectsFlag),
		Remotes:  fleet.ParseCSVList(*remoteFlag),
		Timeout:  *timeoutFlag,
		DryRun:   *dryRun,
		Yes:      *yes,
		JSON:     *jsonOut,
		Workdir:  ".",
		Out:      stdout,
		ErrOut:   stderr,
		Deps: &fleet.FleetRolloutDeps{
			LocalDownProject: func(project string) error {
				_, err := session.RunDown(session.DownOptions{Project: project})
				return err
			},
			LocalUpProject: func(project, workspace string, repos []string) error {
				return session.RunUp(session.UpOptions{
					Project: project,
					Workdir: workspace,
					Repos:   repos,
				})
			},
			InstallBackend: session.RunInstallBackend,
			RunDoctorLocal: func() []bsq.CheckResult {
				return session.RunDoctor(session.DoctorOptions{Workdir: "."})
			},
			RunDoctorRemote: func(host string) []bsq.CheckResult {
				return session.RunRemoteDoctor(session.RemoteDoctorOptions{Host: host})
			},
		},
	}

	res, err := deps.runRollout(context.Background(), opts)
	if *jsonOut {
		data, marshalErr := json.MarshalIndent(res, "", "  ")
		if marshalErr != nil {
			fmt.Fprintf(stderr, "bsq fleet rollout: %v\n", marshalErr)
			return 1
		}
		fmt.Fprintln(stdout, string(data))
	} else if !*dryRun {
		fmt.Fprint(stdout, fleet.RenderFleetRolloutSummary(res))
	}

	if err != nil {
		fmt.Fprintf(stderr, "bsq fleet rollout: %v\n", err)
		return 1
	}
	return 0
}

func defaultIsTTY(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
