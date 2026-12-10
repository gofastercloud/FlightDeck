package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

func TestVerifyAndLandCmd_FlagsAndFormats(t *testing.T) {
	var gotOpts flightdeck.VerifyAndLandOptions
	var out, errBuf bytes.Buffer

	code := runVerifyAndLandCmdWithRunner(
		[]string{"106", "--max-bounces", "4", "--format", "json", "--merge-policy", "ci-green", "--workdir", "/tmp/repo", "--dry-run"},
		&out,
		&errBuf,
		func(_ context.Context, opts flightdeck.VerifyAndLandOptions) (flightdeck.VerifyAndLandReceipt, error) {
			gotOpts = opts
			return flightdeck.VerifyAndLandReceipt{
				PR:            opts.PRNumber,
				HeadSHA:       "abc1234",
				Status:        "dry_run",
				Stage:         "complete",
				CriticVerdict: "PASS",
				CIStatus:      "PASSED",
			}, nil
		},
	)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	if gotOpts.PRNumber != 106 || gotOpts.MaxBounces != 4 || gotOpts.MergePolicy != flightdeck.MergePolicyCIGreen || gotOpts.Workdir != "/tmp/repo" || !gotOpts.DryRun {
		t.Fatalf("unexpected options: %+v", gotOpts)
	}
	var parsed flightdeck.VerifyAndLandReceipt
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid json output %q: %v", out.String(), err)
	}
	if parsed.PR != 106 || parsed.Status != "dry_run" {
		t.Fatalf("unexpected parsed receipt: %+v", parsed)
	}
}

func TestVerifyAndLandCmd_FailureAndUsage(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := runVerifyAndLandCmdWithRunner(nil, &out, &errBuf, nil)
	if code != 2 {
		t.Fatalf("missing PR exit code = %d, want 2", code)
	}

	out.Reset()
	errBuf.Reset()
	code = runVerifyAndLandCmdWithRunner(
		[]string{"--format", "yaml", "99"},
		&out,
		&errBuf,
		func(_ context.Context, opts flightdeck.VerifyAndLandOptions) (flightdeck.VerifyAndLandReceipt, error) {
			return flightdeck.VerifyAndLandReceipt{
				PR:     opts.PRNumber,
				Status: "failed",
				Stage:  "critic",
				Error:  "blocking finding",
			}, errors.New("blocking finding")
		},
	)
	if code != 1 {
		t.Fatalf("runner failure exit code = %d, want 1", code)
	}
	if !strings.Contains(out.String(), "pr: 99") || !strings.Contains(out.String(), "status: failed") {
		t.Fatalf("expected yaml failure receipt, got:\n%s", out.String())
	}
}
