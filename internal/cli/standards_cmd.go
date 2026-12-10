package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/standards"
)

func standardsUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq standards <subcommand> [flags]

Subcommands:
  init     Generate tailored .bsq/standards.md and/or .bsq/publishing-standards.md
  analyze  Inspect codebase and editorial styleguide signals (--mode, --workdir, --json)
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
		return runStandardsInitCmd(rest, stdout, stderr)
	case "analyze", "analyse":
		return runStandardsAnalyzeCmd(rest, stdout, stderr)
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

func runStandardsInitCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("standards init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	modeFlag := fs.String("mode", string(standards.ModeAuto), "standards mode: auto, code, or publishing")
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	dryRunFlag := fs.Bool("dry-run", false, "compute planned files without writing")
	stdoutFlag := fs.Bool("stdout", false, "print generated content to stdout without writing")
	forceFlag := fs.Bool("force", false, "overwrite existing generated files")
	withLintersFlag := fs.Bool("with-linters", false, "also generate .bsq/linters.json for code mode")
	withValeFlag := fs.Bool("with-vale", false, "also generate .vale.ini for publishing mode")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bsq standards init: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	res, err := standards.Init(standards.InitOptions{
		Workdir:     strings.TrimSpace(*workdirFlag),
		Mode:        standards.Mode(strings.TrimSpace(*modeFlag)),
		DryRun:      *dryRunFlag,
		Stdout:      *stdoutFlag,
		Force:       *forceFlag,
		WithLinters: *withLintersFlag,
		WithVale:    *withValeFlag,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq standards init: %v\n", err)
		return 1
	}

	if *jsonFlag {
		return writeStandardsJSON(stdout, stderr, "bsq standards init", res)
	}

	if *stdoutFlag {
		for i, f := range res.Files {
			if i > 0 {
				fmt.Fprintln(stdout)
			}
			fmt.Fprintf(stdout, "=== %s ===\n%s", f.Path, f.Content)
			if !strings.HasSuffix(f.Content, "\n") {
				fmt.Fprintln(stdout)
			}
		}
		return 0
	}

	for _, f := range res.Files {
		fmt.Fprintf(stdout, "[%s] %s\n", f.Action, f.Path)
	}
	return 0
}

func runStandardsAnalyzeCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("standards analyze", flag.ContinueOnError)
	fs.SetOutput(stderr)
	modeFlag := fs.String("mode", string(standards.ModeAuto), "standards mode: auto, code, or publishing")
	workdirFlag := fs.String("workdir", ".", "repository working directory")
	jsonFlag := fs.Bool("json", false, "emit structured JSON output")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bsq standards analyze: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	rep, err := standards.Analyze(strings.TrimSpace(*workdirFlag), standards.Mode(strings.TrimSpace(*modeFlag)))
	if err != nil {
		fmt.Fprintf(stderr, "bsq standards analyze: %v\n", err)
		return 1
	}

	if *jsonFlag {
		return writeStandardsJSON(stdout, stderr, "bsq standards analyze", rep)
	}

	fmt.Fprintf(stdout, "Workdir: %s\n", rep.Workdir)
	fmt.Fprintf(stdout, "Effective modes: %s\n", joinModes(rep.EffectiveModes))
	if len(rep.Languages) > 0 {
		fmt.Fprintf(stdout, "Languages: %s\n", strings.Join(rep.Languages, ", "))
	}
	if len(rep.Frameworks) > 0 {
		fmt.Fprintf(stdout, "Frameworks: %s\n", strings.Join(rep.Frameworks, ", "))
	}
	if len(rep.LinterConfigs) > 0 {
		fmt.Fprintf(stdout, "Linter configs: %s\n", strings.Join(rep.LinterConfigs, ", "))
	}
	if len(rep.TestRunners) > 0 {
		fmt.Fprintf(stdout, "Test runners: %s\n", strings.Join(rep.TestRunners, ", "))
	}
	if len(rep.CIWorkflows) > 0 {
		fmt.Fprintf(stdout, "CI workflows: %s\n", strings.Join(rep.CIWorkflows, ", "))
	}
	if len(rep.RecommendedSkills) > 0 {
		fmt.Fprintf(stdout, "Recommended skills: %s\n", strings.Join(rep.RecommendedSkills, ", "))
	}
	if rep.Publishing != nil {
		fmt.Fprintf(stdout, "Publishing:\n")
		if len(rep.Publishing.SiteGenerators) > 0 {
			fmt.Fprintf(stdout, "  Site generators: %s\n", strings.Join(rep.Publishing.SiteGenerators, ", "))
		}
		if len(rep.Publishing.ContentDirs) > 0 {
			fmt.Fprintf(stdout, "  Content dirs: %s\n", strings.Join(rep.Publishing.ContentDirs, ", "))
		}
		if rep.Publishing.FrontmatterFormat != "" {
			fmt.Fprintf(stdout, "  Frontmatter: %s\n", rep.Publishing.FrontmatterFormat)
		}
		if rep.Publishing.SpellingLocale != "" {
			fmt.Fprintf(stdout, "  Spelling locale: %s\n", rep.Publishing.SpellingLocale)
		}
		if rep.Publishing.HeadingStyle != "" {
			fmt.Fprintf(stdout, "  Heading style: %s\n", rep.Publishing.HeadingStyle)
		}
		if rep.Publishing.CitationStyle != "" {
			fmt.Fprintf(stdout, "  Citation style: %s\n", rep.Publishing.CitationStyle)
		}
		fmt.Fprintf(stdout, "  Sampled files: %d\n", rep.Publishing.SampledFiles)
	}
	return 0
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

func joinModes(modes []standards.Mode) string {
	parts := make([]string, len(modes))
	for i, m := range modes {
		parts[i] = string(m)
	}
	return strings.Join(parts, ", ")
}
