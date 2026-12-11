package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func runGHSubcommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runGHSubcommandWithOptions(args, bsq.GHExecOptions{
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
	})
}

func runGHSubcommandWithOptions(args []string, opts bsq.GHExecOptions) int {
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}

	code, err := bsq.RunGHWrapper(context.Background(), opts, args)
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
	return runGitCredentialSubcommandWithOptions(args, bsq.GitCredentialOptions{}, stdin, stdout, stderr)
}

func runGitCredentialSubcommandWithOptions(
	args []string,
	opts bsq.GitCredentialOptions,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}

	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: bsq git-credential <get|store|erase>")
		return 2
	}

	if err := bsq.RunGitCredential(context.Background(), opts, args[0], stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "bsq git-credential: %v\n", err)
		return 1
	}
	return 0
}
