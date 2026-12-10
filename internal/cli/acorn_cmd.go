package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

func acornUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq acorn <subcommand> [flags]

Subcommands:
  list    List available Acorn domain cartridges (--json, --org-pack <dir>)
  show    Show details for a named Acorn cartridge (<name> [--json] [--org-pack <dir>])
  check   Run deterministic Layer-1 Acorn checks (<threat-model|studio-density|studio-overflow|hostmaster|web-agency> [workdir] [--url <loopback-url>] [--json])`)
}

func runAcornCmd(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		acornUsage(stderr)
		return 2
	}
	sub := strings.TrimSpace(args[0])
	rest := args[1:]
	switch sub {
	case "list":
		return runAcornListCmd(rest, stdout, stderr)
	case "show":
		return runAcornShowCmd(rest, stdout, stderr)
	case "check":
		return runAcornCheckCmd(rest, stdout, stderr)
	case "-h", "--help", "help":
		acornUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "bsq acorn: unknown subcommand %q\n", sub)
		acornUsage(stderr)
		return 2
	}
}

type acornSummaryView struct {
	Name         string             `json:"name"`
	Version      string             `json:"version,omitempty"`
	Source       acorn.SourceKind   `json:"source"`
	ArtifactMode acorn.ArtifactMode `json:"artifact_mode,omitempty"`
	Description  string             `json:"description,omitempty"`
}

func runAcornListCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonFlag := fs.Bool("json", false, "output JSON array")
	orgPackFlag := fs.String("org-pack", "", "optional organisation pack directory (defaults to BSQ_ORG_PACK_DIR)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "bsq acorn list: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	orgPackDir := flightdeck.ResolveOrgPackDir(strings.TrimSpace(*orgPackFlag), ".", os.Getenv)
	summaries, err := acorn.List(acorn.LoadOptions{
		OrgPackDir: orgPackDir,
		Getenv:     os.Getenv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn list: %v\n", err)
		return 1
	}

	if *jsonFlag {
		views := make([]acornSummaryView, 0, len(summaries))
		for _, s := range summaries {
			views = append(views, acornSummaryView{
				Name:         s.Name,
				Version:      s.Version,
				Source:       s.Source,
				ArtifactMode: s.ArtifactMode,
				Description:  s.Description,
			})
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(views); err != nil {
			fmt.Fprintf(stderr, "bsq acorn list: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	if len(summaries) == 0 {
		fmt.Fprintln(stdout, "No Acorn cartridges installed.")
		return 0
	}

	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tVERSION\tSOURCE\tMODE\tDESCRIPTION")
	for _, s := range summaries {
		version := strings.TrimSpace(s.Version)
		if version == "" {
			version = "-"
		}
		mode := string(s.ArtifactMode)
		if mode == "" {
			mode = string(acorn.ArtifactModeCode)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Name, version, s.Source, mode, s.Description)
	}
	_ = tw.Flush()
	return 0
}

type acornDetailView struct {
	Name          string              `json:"name"`
	Version       string              `json:"version,omitempty"`
	Source        acorn.SourceKind    `json:"source"`
	ArtifactMode  acorn.ArtifactMode  `json:"artifact_mode,omitempty"`
	Description   string              `json:"description,omitempty"`
	Personas      []string            `json:"personas,omitempty"`
	Skills        []string            `json:"skills,omitempty"`
	GrantDefaults acorn.GrantDefaults `json:"grant_defaults"`
	RevertCheck   bool                `json:"revert_check"`
	Layer1Cmds    []acorn.Layer1Command `json:"layer1_commands,omitempty"`
	Runtime       acorn.RuntimeConfig `json:"runtime"`
}

func runAcornShowCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonFlag := fs.Bool("json", false, "output JSON")
	orgPackFlag := fs.String("org-pack", "", "optional organisation pack directory (defaults to BSQ_ORG_PACK_DIR)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "bsq acorn show: requires <name>")
		return 2
	}
	name := strings.TrimSpace(fs.Arg(0))

	orgPackDir := flightdeck.ResolveOrgPackDir(strings.TrimSpace(*orgPackFlag), ".", os.Getenv)
	ac, err := acorn.Load(name, acorn.LoadOptions{
		OrgPackDir: orgPackDir,
		Getenv:     os.Getenv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn show: %v\n", err)
		return 1
	}

	personas := make([]string, 0, len(ac.Personas))
	for role := range ac.Personas {
		personas = append(personas, role)
	}
	sort.Strings(personas)

	skills := make([]string, 0, len(ac.Skills))
	for _, sk := range ac.Skills {
		skills = append(skills, sk.Name)
	}
	sort.Strings(skills)

	mode := ac.Manifest.ArtifactMode
	if mode == "" {
		mode = acorn.ArtifactModeCode
	}
	revertCheck := ac.Manifest.Verify.EffectiveRevertCheck(mode)

	if *jsonFlag {
		view := acornDetailView{
			Name:          ac.Manifest.Name,
			Version:       ac.Manifest.Version,
			Source:        ac.Source,
			ArtifactMode:  mode,
			Description:   ac.Manifest.Description,
			Personas:      personas,
			Skills:        skills,
			GrantDefaults: ac.Manifest.GrantDefaults,
			RevertCheck:   revertCheck,
			Layer1Cmds:    ac.Manifest.Verify.Layer1Commands,
			Runtime:       ac.Manifest.Runtime,
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(view); err != nil {
			fmt.Fprintf(stderr, "bsq acorn show: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(stdout, "Name:          %s\n", ac.Manifest.Name)
	if ac.Manifest.Version != "" {
		fmt.Fprintf(stdout, "Version:       %s\n", ac.Manifest.Version)
	}
	fmt.Fprintf(stdout, "Source:        %s\n", ac.Source)
	fmt.Fprintf(stdout, "Artifact Mode: %s\n", mode)
	if ac.Manifest.Description != "" {
		fmt.Fprintf(stdout, "Description:   %s\n", ac.Manifest.Description)
	}
	fmt.Fprintf(stdout, "Personas:      %s\n", formatListOrNone(personas))
	fmt.Fprintf(stdout, "Skills:        %s\n", formatListOrNone(skills))
	fmt.Fprintf(stdout, "Grant Defaults: read_only_repo=%t allow_web_research=%t allowed_write_globs=%s locked_globs=%s\n",
		ac.Manifest.GrantDefaults.ReadOnlyRepo,
		ac.Manifest.GrantDefaults.AllowWebResearch,
		formatListOrNone(ac.Manifest.GrantDefaults.AllowedWriteGlobs),
		formatListOrNone(ac.Manifest.GrantDefaults.LockedGlobs),
	)
	fmt.Fprintf(stdout, "Verify:        revert_check=%t layer1_commands=%d\n", revertCheck, len(ac.Manifest.Verify.Layer1Commands))
	for _, cmd := range ac.Manifest.Verify.Layer1Commands {
		fmt.Fprintf(stdout, "  - %s: %s %s\n", cmd.Name, cmd.Command, strings.Join(cmd.Args, " "))
	}
	fmt.Fprintf(stdout, "Runtime:       preview_port=%t watchdog_active_procs=%s\n",
		ac.Manifest.Runtime.PreviewPort,
		formatListOrNone(ac.Manifest.Runtime.WatchdogActiveProcs),
	)
	if len(ac.Manifest.Runtime.DoctorBinaries) > 0 {
		fmt.Fprintln(stdout, "Doctor Binaries:")
		for _, bin := range ac.Manifest.Runtime.DoctorBinaries {
			req := "optional"
			if bin.Required {
				req = "required"
			}
			if bin.Install != "" {
				fmt.Fprintf(stdout, "  - %s (%s, install: %s)\n", bin.Name, req, bin.Install)
			} else {
				fmt.Fprintf(stdout, "  - %s (%s)\n", bin.Name, req)
			}
		}
	}
	return 0
}

func formatListOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}

func acornCheckUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: bsq acorn check <threat-model|studio-density|studio-overflow|hostmaster|web-agency> [workdir] [--url <loopback-url>] [--json]")
}

func runAcornCheckCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	urlFlag := fs.String("url", "", "loopback preview URL for studio-overflow")
	jsonFlag := fs.Bool("json", false, "output JSON report (hostmaster)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() == 0 {
		acornCheckUsage(stderr)
		return 2
	}

	checkName := strings.TrimSpace(fs.Arg(0))
	remaining := fs.Args()[1:]
	if len(remaining) > 0 {
		fs2 := flag.NewFlagSet("acorn check", flag.ContinueOnError)
		fs2.SetOutput(stderr)
		urlFlag2 := fs2.String("url", *urlFlag, "loopback preview URL for studio-overflow")
		jsonFlag2 := fs2.Bool("json", *jsonFlag, "output JSON report (hostmaster)")
		if err := fs2.Parse(remaining); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		*urlFlag = *urlFlag2
		*jsonFlag = *jsonFlag2
		remaining = fs2.Args()
	}

	if len(remaining) > 1 {
		acornCheckUsage(stderr)
		return 2
	}
	workdir := "."
	if len(remaining) == 1 && strings.TrimSpace(remaining[0]) != "" {
		workdir = remaining[0]
	}

	var (
		diags []string
		err   error
	)
	switch checkName {
	case "threat-model":
		diags, err = acorn.CheckThreatModel(workdir)
	case "studio-density":
		diags, err = acorn.CheckStudioDensity(workdir)
	case "studio-overflow":
		previewURL := resolveStudioOverflowURL(*urlFlag, os.Getenv)
		diags, err = acorn.CheckStudioOverflow(workdir, previewURL, exec.LookPath)
	case "hostmaster":
		return runHostmasterCheckCmd(workdir, *jsonFlag, stdout, stderr)
	case "web-agency":
		return runWebAgencyCheckCmd(workdir, *urlFlag, *jsonFlag, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "bsq acorn check: unknown check %q\n", checkName)
		acornCheckUsage(stderr)
		return 2
	}

	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn check %s: %v\n", checkName, err)
		return 1
	}
	if len(diags) > 0 {
		for _, d := range diags {
			fmt.Fprintln(stdout, d)
		}
		return 1
	}
	return 0
}

func resolveStudioOverflowURL(flagURL string, getenv func(string) string) string {
	if trimmed := strings.TrimSpace(flagURL); trimmed != "" {
		return trimmed
	}
	if getenv == nil {
		return ""
	}
	for _, key := range []string{"BSQ_PORT_HTTP", "FLIGHTDECK_PORT_HTTP"} {
		raw := strings.TrimSpace(getenv(key))
		if raw == "" {
			continue
		}
		port, err := strconv.Atoi(raw)
		if err == nil && port >= 1 && port <= 65535 {
			return fmt.Sprintf("http://127.0.0.1:%d", port)
		}
	}
	return ""
}

func runHostmasterCheckCmd(workdir string, jsonOut bool, stdout, stderr io.Writer) int {
	report, err := acorn.CheckHostmaster(workdir)
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn check hostmaster: %v\n", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bsq acorn check hostmaster: encode json: %v\n", err)
			return 1
		}
		if !report.Passed {
			return 1
		}
		return 0
	}
	for _, f := range report.Findings {
		fmt.Fprintf(stdout, "%s:%d:1: %s: [%s] %s\n", f.File, f.Line, strings.ToLower(f.Severity), f.Rule, f.Message)
	}
	if !report.Passed {
		return 1
	}
	return 0
}

func runWebAgencyCheckCmd(workdir, previewURL string, jsonOut bool, stdout, stderr io.Writer) int {
	report, err := acorn.CheckWebAgency(workdir, acorn.WebAgencyCheckOptions{
		PreviewURL: strings.TrimSpace(previewURL),
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn check web-agency: %v\n", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bsq acorn check web-agency: encode json: %v\n", err)
			return 1
		}
		if !report.Passed {
			return 1
		}
		return 0
	}
	for _, f := range report.Findings {
		fmt.Fprintf(stdout, "%s:%d:1: %s: [%s] %s\n", f.File, f.Line, strings.ToLower(f.Severity), f.Rule, f.Message)
	}
	if report.LighthouseSkipped && report.SkipReason != "" {
		fmt.Fprintf(stdout, "lighthouse: skipped (%s)\n", report.SkipReason)
	}
	if !report.Passed {
		return 1
	}
	return 0
}
