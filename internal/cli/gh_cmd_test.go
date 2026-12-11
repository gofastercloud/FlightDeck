package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

type cliStubTokenSource struct {
	token string
	err   error
}

func (s cliStubTokenSource) TokenFor(_ context.Context, _ string, _ ...string) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	return s.token, nil
}

func TestRunGHSubcommand_ForwardsFlagsAndExitCodes(t *testing.T) {
	binDir := t.TempDir()
	fakeGH := filepath.Join(binDir, "gh")
	script := `#!/bin/sh
set -eu
if [ "${1:-}" = "--fail" ]; then
  exit 7
fi
printf "TOKEN=%s ARGS=%s\n" "${GH_TOKEN:-}" "$*"
`
	if err := os.WriteFile(fakeGH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runGHSubcommandWithOptions(
		[]string{"pr", "list", "--help", "-R", "gofastercloud/bordersquirrel", "--json", "number"},
		bsq.GHExecOptions{
			GHBin:       fakeGH,
			BaseEnv:     []string{"PATH=" + os.Getenv("PATH"), "GH_CONFIG_DIR=" + t.TempDir()},
			TokenSource: cliStubTokenSource{token: "ghs_cli_gh_token"},
			Stdin:       strings.NewReader(""),
			Stdout:      &stdout,
			Stderr:      &stderr,
		},
	)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	wantOut := "TOKEN=ghs_cli_gh_token ARGS=pr list --help -R gofastercloud/bordersquirrel --json number\n"
	if stdout.String() != wantOut {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantOut)
	}

	stdout.Reset()
	stderr.Reset()
	code = runGHSubcommandWithOptions(
		[]string{"--fail"},
		bsq.GHExecOptions{
			GHBin:       fakeGH,
			BaseEnv:     []string{"PATH=" + os.Getenv("PATH")},
			TokenSource: cliStubTokenSource{token: "ghs_cli_gh_token"},
			Stdout:      &stdout,
			Stderr:      &stderr,
		},
	)
	if code != 7 {
		t.Fatalf("exit code = %d, want 7", code)
	}
}

func TestRunGitCredentialSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer

	// Missing op -> exit 2
	code := runGitCredentialSubcommand(nil, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("missing op exit code = %d, want 2", code)
	}

	// get on github.com -> exit 0 with credential output
	stdout.Reset()
	stderr.Reset()
	code = runGitCredentialSubcommandWithOptions(
		[]string{"get"},
		bsq.GitCredentialOptions{TokenSource: cliStubTokenSource{token: "ghs_cred_cli_token"}},
		strings.NewReader("protocol=https\nhost=github.com\npath=gofastercloud/bordersquirrel.git\n\n"),
		&stdout,
		&stderr,
	)
	if code != 0 {
		t.Fatalf("get exit code = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "username=x-access-token\npassword=ghs_cred_cli_token\n") {
		t.Fatalf("unexpected credential stdout:\n%s", stdout.String())
	}

	// store -> exit 0
	stdout.Reset()
	stderr.Reset()
	code = runGitCredentialSubcommand([]string{"store"}, strings.NewReader("host=github.com\n\n"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("store exit code = %d, want 0", code)
	}

	// unsupported op -> exit 1
	stdout.Reset()
	stderr.Reset()
	code = runGitCredentialSubcommand([]string{"bogus"}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("unsupported op exit code = %d, want 1", code)
	}
}
