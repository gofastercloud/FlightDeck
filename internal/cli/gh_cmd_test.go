package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/gh"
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
		gh.GHExecOptions{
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
		gh.GHExecOptions{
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
		gh.GitCredentialOptions{TokenSource: cliStubTokenSource{token: "ghs_cred_cli_token"}},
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

func TestMain_RoutesGHAndGitCredential(t *testing.T) {
	binDir := t.TempDir()
	fakeGH := filepath.Join(binDir, "gh")
	script := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(fakeGH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BSQ_GH_APP_ID", "")
	t.Setenv("BSQ_GH_APP_INSTALLATION_ID", "")
	t.Setenv("BSQ_GH_APP_PRIVATE_KEY_PATH", "")
	t.Setenv("BSQ_GH_APP_CONFIG_DIR", t.TempDir())
	t.Setenv("FLIGHTDECK_GH_APP_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	if code := Main([]string{"bsq", "gh", "pr", "list"}, "test"); code != 0 {
		t.Fatalf("Main(gh) exit code = %d, want 0", code)
	}
	if code := Main([]string{"bsq", "git-credential"}, "test"); code != 2 {
		t.Fatalf("Main(git-credential missing op) exit code = %d, want 2", code)
	}
	if code := Main([]string{"bsq", "git-credential", "store"}, "test"); code != 0 {
		t.Fatalf("Main(git-credential store) exit code = %d, want 0", code)
	}
	if code := Main([]string{"bsq", "git-credential", "bogus"}, "test"); code != 1 {
		t.Fatalf("Main(git-credential bogus) exit code = %d, want 1", code)
	}
}

func TestRunGHSubcommand_RoutesSetup(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runGHSubcommandWithOptions([]string{"setup", "--help"}, gh.GHExecOptions{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if code != 0 {
		t.Fatalf("gh setup --help exit code = %d, want 0 (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Usage: bsq gh setup") {
		t.Fatalf("expected setup usage text, got: %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runGHSubcommandWithOptions([]string{"setup", "--unknown-flag"}, gh.GHExecOptions{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if code != 2 {
		t.Fatalf("gh setup --unknown-flag exit code = %d, want 2", code)
	}
}
