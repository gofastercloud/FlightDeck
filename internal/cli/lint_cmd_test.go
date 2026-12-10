package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func TestRunLintCmd_HumanAndJSONModes(t *testing.T) {
	t.Run("passes with exit 0 and forwards flags", func(t *testing.T) {
		var gotOpts bsq.LinterRunOptions
		var stdout, stderr bytes.Buffer
		code := runLintCmd([]string{"--workdir", "/tmp/repo", "--org-pack", "/tmp/org", "--changed-only", "--skip-builtin"}, &stdout, &stderr, func(_ context.Context, opts bsq.LinterRunOptions) (bsq.LinterSuiteResult, error) {
			gotOpts = opts
			return bsq.LinterSuiteResult{
				Passed: true,
				Results: []bsq.LinterResult{
					{Name: "go-vet", Severity: bsq.SeverityBlocking, Passed: true, Summary: "ok"},
					{Name: "ruff", Severity: bsq.SeverityBlocking, Passed: true, Skipped: true, SkipReason: "language/project not detected"},
				},
			}, nil
		})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
		}
		if gotOpts.Workdir != "/tmp/repo" || gotOpts.OrgPackDir != "/tmp/org" || !gotOpts.ChangedOnly || !gotOpts.SkipBuiltin {
			t.Fatalf("unexpected forwarded options: %+v", gotOpts)
		}
		out := stdout.String()
		if !strings.Contains(out, "[PASS] go-vet") || !strings.Contains(out, "[SKIP] ruff") || !strings.Contains(out, "lint: PASS") {
			t.Fatalf("unexpected human output:\n%s", out)
		}
	})

	t.Run("fails with exit 1 on blocking failure and supports --json", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runLintCmd([]string{"--json"}, &stdout, &stderr, func(_ context.Context, _ bsq.LinterRunOptions) (bsq.LinterSuiteResult, error) {
			return bsq.LinterSuiteResult{
				Passed: false,
				Results: []bsq.LinterResult{
					{Name: "go-vet", Severity: bsq.SeverityBlocking, Passed: false, ExitCode: 1, Summary: "unreachable code"},
				},
				BlockingFindings: []bsq.BlockingFinding{
					{Code: bsq.FindingLinterFailed, Severity: bsq.SeverityBlocking, File: "main.go", Line: 10, Message: "[go-vet] unreachable code"},
				},
			}, nil
		})
		if code != 1 {
			t.Fatalf("expected exit 1, got %d", code)
		}
		var parsed bsq.LinterSuiteResult
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("invalid json output: %v\n%s", err, stdout.String())
		}
		if parsed.Passed || len(parsed.BlockingFindings) != 1 {
			t.Fatalf("unexpected parsed json: %+v", parsed)
		}
	})

	t.Run("help returns exit 0", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runLintCmd([]string{"--help"}, &stdout, &stderr, nil)
		if code != 0 {
			t.Fatalf("expected exit 0 on --help, got %d (stderr=%s)", code, stderr.String())
		}
	})

	t.Run("invalid flag returns exit 2", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runLintCmd([]string{"--no-such-flag"}, &stdout, &stderr, nil)
		if code != 2 {
			t.Fatalf("expected exit 2 on invalid flag, got %d", code)
		}
	})
}
