package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/standards"
)

type standardsInitPlan struct {
	Workdir      string `json:"workdir"`
	Mode         string `json:"mode"`
	Force        bool   `json:"force"`
	DispatchedTo string `json:"dispatched_to,omitempty"`
	Instruction  string `json:"instruction"`
}

func standardsUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq standards <subcommand> [flags]

Subcommands:
  init     Render or dispatch declarative standards-init instructions (--mode, --workdir, --force, --session, --dry-run, --json)
  analyze  Dry-run/prompt alias for standards init (--mode, --workdir, --session, --dry-run, --json)
  show     Display monotonically merged standards across org, repo, user, and built-in tiers`)
}

func runStandardsCmd(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		standardsUsage(stderr)
		return 2
	}
	sub := strings.TrimSpace(args[0])
	rest := args[1:]
	switch sub {
	case "init":
		return runStandardsInstructionCmd("init", false, rest, stdout, stderr, defaultStandardsDispatch)
	case "analyze", "analyse":
		return runStandardsInstructionCmd("analyze", true, rest, stdout, stderr, defaultStandardsDispatch)
	case "show":
		return runStandardsShowCmd(rest, stdout, stderr)
	case "-h", "--help", "help":
		standardsUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "bsq standards: unknown subcommand %q\n", sub)
		standardsUsage(stderr)
		return 2
	}
}

func runStandardsInstructionCmd(
	sub string,
	defaultDryRun bool,
	args []string,
	stdout, stderr io.Writer,
	dispatch func(session, instruction string) error,
) int {
	fs := flag.NewFlagSet("standards "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	modeFlag := fs.String("mode", string(standards.ModeAuto), "standards mode: auto, code, or publishing")
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	sessionFlag := fs.String("session", "", "optional live Rex session to dispatch instruction into")
	dryRunFlag := fs.Bool("dry-run", defaultDryRun, "print rendered declarative instruction without dispatching")
	jsonFlag := fs.Bool("json", false, "emit structured JSON payload")
	var forceFlag *bool
	if sub == "init" {
		forceFlag = fs.Bool("force", false, "allow overwriting existing standards files")
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bsq standards %s: unexpected argument %q\n", sub, fs.Arg(0))
		return 2
	}

	mode, err := standards.NormaliseMode(standards.Mode(strings.TrimSpace(*modeFlag)))
	if err != nil {
		fmt.Fprintf(stderr, "bsq standards %s: %v\n", sub, err)
		return 2
	}

	workdir := strings.TrimSpace(*workdirFlag)
	if workdir == "" {
		workdir = "."
	}
	force := forceFlag != nil && *forceFlag
	instruction := standards.BuildInitInstruction(workdir, string(mode), force)

	plan := standardsInitPlan{
		Workdir:     workdir,
		Mode:        string(mode),
		Force:       force,
		Instruction: instruction,
	}

	session := strings.TrimSpace(*sessionFlag)
	if session != "" && !*dryRunFlag {
		if dispatch == nil {
			dispatch = defaultStandardsDispatch
		}
		if err := dispatch(session, instruction); err != nil {
			fmt.Fprintf(stderr, "bsq standards %s: dispatch to session %q: %v\n", sub, session, err)
			return 1
		}
		plan.DispatchedTo = session
	}

	if *jsonFlag {
		return writeStandardsJSON(stdout, stderr, "bsq standards "+sub, plan)
	}

	fmt.Fprint(stdout, instruction)
	if !strings.HasSuffix(instruction, "\n") {
		fmt.Fprintln(stdout)
	}
	return 0
}

func defaultStandardsDispatch(session, instruction string) error {
	if out, err := exec.Command("rex", "send", "-s", session, "-b", "orchestrator", "--", instruction).CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	if out, err := exec.Command("rex", "send-key", "-s", session, "-b", "orchestrator", "enter").CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	return nil
}

func runStandardsShowCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("standards show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	modeFlag := fs.String("mode", string(standards.ModeCode), "standards mode: code or publishing")
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	orgPackFlag := fs.String("org-pack", "", "optional read-only organisation pack directory (defaults to BSQ_ORG_PACK_DIR)")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bsq standards show: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	mode, err := standards.NormaliseMode(standards.Mode(strings.TrimSpace(*modeFlag)))
	if err != nil {
		fmt.Fprintf(stderr, "bsq standards show: %v\n", err)
		return 2
	}
	if mode == standards.ModeAuto {
		mode = standards.ModeCode
	}

	opts := standards.LoadOptions{
		Workdir:    strings.TrimSpace(*workdirFlag),
		OrgPackDir: strings.TrimSpace(*orgPackFlag),
		Getenv:     os.Getenv,
	}

	var resolved standards.Resolved
	if mode == standards.ModePublishing {
		resolved, err = standards.LoadPublishingStandards(opts)
	} else {
		resolved, err = standards.LoadCodingStandards(opts)
	}
	if err != nil {
		fmt.Fprintf(stderr, "bsq standards show: %v\n", err)
		return 1
	}

	if *jsonFlag {
		return writeStandardsJSON(stdout, stderr, "bsq standards show", resolved)
	}

	if resolved.Merged == "" {
		fmt.Fprintf(stdout, "No %s standards configured.\n", resolved.Kind)
		return 0
	}
	fmt.Fprintln(stdout, resolved.Merged)
	return 0
}

func writeStandardsJSON(stdout, stderr io.Writer, prefix string, v any) int {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(stderr, "%s: encode json: %v\n", prefix, err)
		return 1
	}
	return 0
}
