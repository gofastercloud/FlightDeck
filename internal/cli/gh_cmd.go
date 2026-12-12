package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/gofastercloud/bordersquirrel/internal/gh"
)

func runGHSubcommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runGHSubcommandWithOptions(args, gh.GHExecOptions{
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
	})
}

func runGHSubcommandWithOptions(args []string, opts gh.GHExecOptions) int {
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	opts.Stdout, opts.Stderr = defaultStdio(opts.Stdout, opts.Stderr)

	if len(args) > 0 && args[0] == "setup" {
		return gh.RunGHSetupCLI(context.Background(), opts, args[1:])
	}

	code, err := gh.RunGHWrapper(context.Background(), opts, args)
	if err != nil {
		fmt.Fprintf(opts.Stderr, "bsq gh: %v\n", err)
		if code == 0 {
			return 1
		}
		return code
	}
	return code
}

func runGitCredentialSubcommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runGitCredentialSubcommandWithOptions(args, gh.GitCredentialOptions{}, stdin, stdout, stderr)
}

func runGitCredentialSubcommandWithOptions(
	args []string,
	opts gh.GitCredentialOptions,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	if stdin == nil {
		stdin = os.Stdin
	}
	stdout, stderr = defaultStdio(stdout, stderr)

	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: bsq git-credential <get|store|erase>")
		return 2
	}

	if err := gh.RunGitCredential(context.Background(), opts, args[0], stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "bsq git-credential: %v\n", err)
		return 1
	}
	return 0
}
