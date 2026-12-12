package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"io"
	"strings"
	"testing"
	"time"
)

func TestRunFleetRolloutCmd_MissingYesNonTTYGuard(t *testing.T) {
	called := false
	var stdout, stderr bytes.Buffer
	code := runFleetRolloutCmd(
		[]string{"--target", "v1.3.0"},
		strings.NewReader(""),
		&stdout,
		&stderr,
		fleetRolloutDeps{
			isTTY: func(io.Reader) bool { return false },
			runRollout: func(context.Context, fleet.FleetRolloutOptions) (fleet.FleetRolloutResult, error) {
				called = true
				return fleet.FleetRolloutResult{}, nil
			},
		},
	)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr=%q)", code, stderr.String())
	}
	if called {
		t.Fatal("runRollout should not be called without --yes or --dry-run in non-TTY mode")
	}
	if !strings.Contains(stderr.String(), "--yes") || !strings.Contains(stderr.String(), "--dry-run") {
		t.Fatalf("stderr = %q, want guidance mentioning --yes and --dry-run", stderr.String())
	}
}

func TestRunFleetRolloutCmd_DryRunFlagPassesThrough(t *testing.T) {
	var gotOpts fleet.FleetRolloutOptions
	var stdout, stderr bytes.Buffer
	code := runFleetRolloutCmd(
		[]string{"--dry-run", "--target", "v1.3.0", "--projects", "proj-alpha,proj-beta", "--remote", "remote-a,remote-b"},
		strings.NewReader(""),
		&stdout,
		&stderr,
		fleetRolloutDeps{
			isTTY: func(io.Reader) bool { return false },
			runRollout: func(_ context.Context, opts fleet.FleetRolloutOptions) (fleet.FleetRolloutResult, error) {
				gotOpts = opts
				return fleet.FleetRolloutResult{Target: opts.Target, DryRun: true}, nil
			},
		},
	)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	if !gotOpts.DryRun || gotOpts.Target != "v1.3.0" {
		t.Fatalf("unexpected opts: %+v", gotOpts)
	}
	if len(gotOpts.Projects) != 2 || gotOpts.Projects[0] != "proj-alpha" || gotOpts.Projects[1] != "proj-beta" {
		t.Fatalf("gotOpts.Projects = %v", gotOpts.Projects)
	}
	if len(gotOpts.Remotes) != 2 || gotOpts.Remotes[0] != "remote-a" || gotOpts.Remotes[1] != "remote-b" {
		t.Fatalf("gotOpts.Remotes = %v", gotOpts.Remotes)
	}
}

func TestRunFleetRolloutCmd_YesAndJSONOutput(t *testing.T) {
	var gotOpts fleet.FleetRolloutOptions
	var stdout, stderr bytes.Buffer
	code := runFleetRolloutCmd(
		[]string{"--yes", "--json", "--timeout", "2m", "--target", "local"},
		strings.NewReader(""),
		&stdout,
		&stderr,
		fleetRolloutDeps{
			isTTY: func(io.Reader) bool { return false },
			runRollout: func(_ context.Context, opts fleet.FleetRolloutOptions) (fleet.FleetRolloutResult, error) {
				gotOpts = opts
				return fleet.FleetRolloutResult{
					Target:       opts.Target,
					Timeout:      opts.Timeout,
					LocalVersion: "v1.3.0",
				}, nil
			},
		},
	)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	if gotOpts.Timeout != 2*time.Minute || !gotOpts.Yes || !gotOpts.JSON {
		t.Fatalf("unexpected opts: %+v", gotOpts)
	}
	var decoded fleet.FleetRolloutResult
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, stdout.String())
	}
	if decoded.Target != "local" || decoded.LocalVersion != "v1.3.0" {
		t.Fatalf("decoded = %+v", decoded)
	}
}

func TestRunFleetCmd_RolloutSubcommandRouting(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runFleetCmdWithDeps([]string{"rollout", "--timeout", "0s"}, strings.NewReader(""), &stdout, &stderr, fleetCmdDeps{})
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--timeout must be positive") {
		t.Fatalf("stderr = %q, want --timeout validation error", stderr.String())
	}
}
