package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/session"
	"io"
	"strings"
	"testing"
)

func TestRunBackfillSubcommand_FlagsPassed(t *testing.T) {
	t.Parallel()

	var gotOpts session.BackfillOptions
	var stdout, stderr bytes.Buffer

	code := runBackfillSubcommandWithRunner(
		[]string{
			"--acorn", "threat-model",
			"--workdir", "/tmp/repo",
			"--org-pack", "/tmp/org",
			"--session", "BS-sec",
			"--dry-run",
			"--json",
		},
		&stdout,
		&stderr,
		func(opts session.BackfillOptions, w io.Writer) (session.BackfillPlan, error) {
			gotOpts = opts
			_, _ = io.WriteString(w, `{"acorn":"threat-model"}`+"\n")
			return session.BackfillPlan{Acorn: "threat-model"}, nil
		},
	)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	if gotOpts.Acorn != "threat-model" {
		t.Errorf("Acorn = %q, want threat-model", gotOpts.Acorn)
	}
	if gotOpts.Workdir != "/tmp/repo" {
		t.Errorf("Workdir = %q, want /tmp/repo", gotOpts.Workdir)
	}
	if gotOpts.OrgPackDir != "/tmp/org" {
		t.Errorf("OrgPackDir = %q, want /tmp/org", gotOpts.OrgPackDir)
	}
	if gotOpts.Session != "BS-sec" {
		t.Errorf("Session = %q, want BS-sec", gotOpts.Session)
	}
	if !gotOpts.DryRun {
		t.Errorf("DryRun = false, want true")
	}
	if !gotOpts.JSON {
		t.Errorf("JSON = false, want true")
	}
	if !strings.Contains(stdout.String(), `"acorn":"threat-model"`) {
		t.Errorf("unexpected stdout: %s", stdout.String())
	}
}

func TestRunBackfillSubcommand_UsageAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("help exits 0", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := runBackfillSubcommand([]string{"--help"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("--help exit code = %d, want 0", code)
		}
		if !strings.Contains(stderr.String(), "Usage: bsq backfill") {
			t.Errorf("expected usage on stderr, got: %s", stderr.String())
		}
	})

	t.Run("unknown flag exits 2", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := runBackfillSubcommand([]string{"--bogus"}, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("unknown flag exit code = %d, want 2", code)
		}
	})

	t.Run("unexpected positional arg exits 2", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := runBackfillSubcommand([]string{"extra"}, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("positional arg exit code = %d, want 2", code)
		}
		if !strings.Contains(stderr.String(), "unexpected argument") {
			t.Errorf("expected unexpected argument error, got: %s", stderr.String())
		}
	})

	t.Run("runner error exits 1", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := runBackfillSubcommandWithRunner(
			[]string{"--acorn", "press"},
			&stdout,
			&stderr,
			func(session.BackfillOptions, io.Writer) (session.BackfillPlan, error) {
				return session.BackfillPlan{}, errors.New("no backfill spec")
			},
		)
		if code != 1 {
			t.Fatalf("runner error exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "bsq backfill: no backfill spec") {
			t.Errorf("unexpected stderr: %s", stderr.String())
		}
	})
}

func TestRunBackfillSubcommand_EndToEnd(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	code := runBackfillSubcommand(
		[]string{"--acorn", "software-architect", "--workdir", t.TempDir(), "--dry-run", "--json"},
		&stdout,
		&stderr,
	)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%s)", code, stderr.String())
	}

	var plan session.BackfillPlan
	if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil {
		t.Fatalf("unmarshal JSON output: %v\nraw: %s", err, stdout.String())
	}
	if plan.Acorn != "architect" {
		t.Errorf("plan.Acorn = %q, want architect", plan.Acorn)
	}
	if !strings.Contains(plan.Instruction, "source: backfill") {
		t.Errorf("expected provenance in instruction, got: %s", plan.Instruction)
	}
	if plan.WorkerModel != "gemini-4-neon-medium" || plan.CriticModel != "gemini-4-neon-high" {
		t.Errorf("expected Neon defaults on software-architect backfill plan, got worker=%q critic=%q", plan.WorkerModel, plan.CriticModel)
	}
	if !strings.Contains(plan.Instruction, "## Target Models") {
		t.Errorf("expected ## Target Models section in instruction, got: %s", plan.Instruction)
	}
}

func TestMain_BackfillDispatch(t *testing.T) {
	t.Parallel()

	code := Main([]string{"bsq", "backfill", "--acorn", "software-architect", "--workdir", t.TempDir(), "--dry-run", "--json"}, "dev")
	if code != 0 {
		t.Fatalf("Main(bsq backfill --dry-run --json) = %d, want 0", code)
	}

	badCode := Main([]string{"bsq", "backfill", "--bogus"}, "dev")
	if badCode != 2 {
		t.Fatalf("Main(bsq backfill --bogus) = %d, want 2", badCode)
	}
}
