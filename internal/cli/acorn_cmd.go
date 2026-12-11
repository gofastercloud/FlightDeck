package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const acornInstallTimeout = 2 * time.Minute

func acornUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq acorn <subcommand> [flags]

Subcommands:
  list     List available Acorn domain cartridges (--all, --tier <1|2|3|4|all>, --json, --org-pack <dir>)
  show     Show details for a named Acorn cartridge (<name> [--json] [--org-pack <dir>])
  check    Run deterministic Layer-1 Acorn checks (<security|architect|devops|qa-engineer|web-designer|technical-writer|proof|studio-density|studio-overflow> [workdir] [--url <loopback-url>] [--json])
  init     Scaffold a new Tier 4 custom Acorn cartridge (<name> [--dir <path>] [--mode code|document|proof] [--tier 4] [--json])
  install  Install a user-tier Acorn cartridge from a Git URL or local directory (<git-url|local-path> [--force] [--json])
  remove   Remove an installed user-tier Acorn cartridge (<name> [--json])
  verify   Verify an Acorn cartridge directory or installed cartridge (<name|path> [--org-pack <dir>] [--json])`)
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
	case "init":
		return runAcornInitCmd(rest, stdout, stderr)
	case "install":
		return runAcornInstallCmd(rest, stdout, stderr)
	case "remove":
		return runAcornRemoveCmd(rest, stdout, stderr)
	case "verify":
		return runAcornVerifyCmd(rest, stdout, stderr)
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
	Tier         int                `json:"tier"`
	TierLabel    string             `json:"tier_label"`
	Aliases      []string           `json:"aliases,omitempty"`
	Version      string             `json:"version,omitempty"`
	Source       acorn.SourceKind   `json:"source"`
	SourceTier   string             `json:"source_tier,omitempty"`
	ArtifactMode acorn.ArtifactMode `json:"artifact_mode,omitempty"`
	Description  string             `json:"description,omitempty"`
}

func formatSourceTier(s acorn.SourceKind) string {
	switch s {
	case acorn.SourceOrg:
		return "org-pack"
	case acorn.SourceUser:
		return "user"
	case acorn.SourceBuiltin:
		return "built-in"
	default:
		return string(s)
	}
}

func runAcornListCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonFlag := fs.Bool("json", false, "output JSON array")
	allFlag := fs.Bool("all", false, "include built-in Tier 2 and Tier 3 cartridges")
	tierFlag := fs.String("tier", "", "filter by tier (1, 2, 3, 4, or all)")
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

	filterAll := *allFlag
	filterTier := 0
	if rawTier := strings.TrimSpace(*tierFlag); rawTier != "" {
		if strings.EqualFold(rawTier, "all") {
			filterAll = true
		} else {
			norm := strings.TrimPrefix(strings.ToLower(rawTier), "tier-")
			n, err := strconv.Atoi(norm)
			if err != nil || n < acorn.TierCore || n > acorn.TierCustom {
				fmt.Fprintf(stderr, "bsq acorn list: invalid --tier %q (must be 1, 2, 3, 4, or all)\n", rawTier)
				return 2
			}
			filterTier = n
		}
	}

	orgPackDir := bsq.ResolveOrgPackDir(strings.TrimSpace(*orgPackFlag), ".", os.Getenv)
	allSummaries, err := acorn.List(acorn.LoadOptions{
		OrgPackDir: orgPackDir,
		Getenv:     os.Getenv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn list: %v\n", err)
		return 1
	}

	summaries := make([]acorn.Summary, 0, len(allSummaries))
	for _, s := range allSummaries {
		if filterTier > 0 {
			if s.Tier == filterTier {
				summaries = append(summaries, s)
			}
			continue
		}
		if filterAll || s.Tier == acorn.TierCore || s.Source == acorn.SourceUser || s.Source == acorn.SourceOrg {
			summaries = append(summaries, s)
		}
	}

	if *jsonFlag {
		views := make([]acornSummaryView, 0, len(summaries))
		for _, s := range summaries {
			views = append(views, acornSummaryView{
				Name:         s.Name,
				Tier:         s.Tier,
				TierLabel:    acorn.FormatTierLabel(s.Tier),
				Aliases:      s.Aliases,
				Version:      s.Version,
				Source:       s.Source,
				SourceTier:   formatSourceTier(s.Source),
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
	fmt.Fprintln(tw, "NAME\tTIER\tVERSION\tSOURCE\tMODE\tDESCRIPTION")
	for _, s := range summaries {
		version := strings.TrimSpace(s.Version)
		if version == "" {
			version = "-"
		}
		mode := string(s.ArtifactMode)
		if mode == "" {
			mode = string(acorn.ArtifactModeCode)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.Name, acorn.FormatTierLabel(s.Tier), version, formatSourceTier(s.Source), mode, s.Description)
	}
	_ = tw.Flush()
	return 0
}

type acornDetailView struct {
	Name          string                `json:"name"`
	Tier          int                   `json:"tier"`
	TierLabel     string                `json:"tier_label"`
	Aliases       []string              `json:"aliases,omitempty"`
	Version       string                `json:"version,omitempty"`
	Source        acorn.SourceKind      `json:"source"`
	ArtifactMode  acorn.ArtifactMode    `json:"artifact_mode,omitempty"`
	Models        *acorn.ModelDefaults  `json:"models,omitempty"`
	Description   string                `json:"description,omitempty"`
	Personas      []string              `json:"personas,omitempty"`
	Skills        []string              `json:"skills,omitempty"`
	GrantDefaults acorn.GrantDefaults   `json:"grant_defaults"`
	RevertCheck   bool                  `json:"revert_check"`
	Layer1Cmds    []acorn.Layer1Command `json:"layer1_commands,omitempty"`
	Runtime       acorn.RuntimeConfig   `json:"runtime"`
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

	orgPackDir := bsq.ResolveOrgPackDir(strings.TrimSpace(*orgPackFlag), ".", os.Getenv)
	ac, err := acorn.Load(name, acorn.LoadOptions{
		OrgPackDir: orgPackDir,
		Getenv:     os.Getenv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn show: %v\n", err)
		return 1
	}
	if ac.LoadedViaAlias != "" {
		fmt.Fprintf(stderr, "warning: acorn %q is deprecated; use %q instead\n", ac.LoadedViaAlias, ac.Manifest.Name)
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
			Tier:          ac.Manifest.Tier,
			TierLabel:     acorn.FormatTierLabel(ac.Manifest.Tier),
			Aliases:       ac.Manifest.Aliases,
			Version:       ac.Manifest.Version,
			Source:        ac.Source,
			ArtifactMode:  mode,
			Models:        ac.Manifest.Models,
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
	fmt.Fprintf(stdout, "Tier:          %s\n", acorn.FormatTierLabel(ac.Manifest.Tier))
	if len(ac.Manifest.Aliases) > 0 {
		fmt.Fprintf(stdout, "Aliases:       %s\n", strings.Join(ac.Manifest.Aliases, ", "))
	}
	if ac.Manifest.Version != "" {
		fmt.Fprintf(stdout, "Version:       %s\n", ac.Manifest.Version)
	}
	fmt.Fprintf(stdout, "Source:        %s\n", ac.Source)
	fmt.Fprintf(stdout, "Artifact Mode: %s\n", mode)
	if m := ac.Manifest.Models; m != nil && (m.CoS != "" || m.CTO != "" || m.Worker != "" || m.Critic != "") {
		fmt.Fprintf(stdout, "Models:        cos=%s cto=%s worker=%s critic=%s\n",
			formatModelOrInherit(m.CoS),
			formatModelOrInherit(m.CTO),
			formatModelOrInherit(m.Worker),
			formatModelOrInherit(m.Critic),
		)
	} else {
		fmt.Fprintln(stdout, "Models:        inherit")
	}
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

func formatModelOrInherit(model string) string {
	if strings.TrimSpace(model) == "" {
		return "inherit"
	}
	return model
}

func acornCheckUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: bsq acorn check <security|architect|devops|qa-engineer|web-designer|visual-reviewer|technical-writer|proof|studio-density|studio-overflow> [workdir] [--url <loopback-url>] [--cmd <preview-cmd>] [--out <artifact-dir>] [--skip-playwright] [--json]")
}

func runAcornCheckCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	urlFlag := fs.String("url", "", "loopback preview URL for web-designer, visual-reviewer, or studio-overflow")
	cmdFlag := fs.String("cmd", "", "preview server command for visual-reviewer")
	outFlag := fs.String("out", "", "artifact output directory for visual-reviewer screenshots")
	skipPlaywrightFlag := fs.Bool("skip-playwright", false, "skip headless Playwright browser checks in visual-reviewer")
	jsonFlag := fs.Bool("json", false, "output JSON report")
	fs.Usage = func() { acornCheckUsage(stdout) }

	positional, err := parseFlagsMixed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) == 0 {
		acornCheckUsage(stderr)
		return 2
	}

	checkName := strings.TrimSpace(positional[0])
	remaining := positional[1:]

	if len(remaining) > 1 {
		acornCheckUsage(stderr)
		return 2
	}
	workdir := "."
	if len(remaining) == 1 && strings.TrimSpace(remaining[0]) != "" {
		workdir = remaining[0]
	}

	if canon, deprecated := acorn.ResolveAlias(checkName); deprecated {
		fmt.Fprintf(stderr, "warning: acorn check %q is deprecated; use %q instead\n", checkName, canon)
	}

	var diags []string
	switch checkName {
	case "security", "threat-model":
		diags, err = acorn.CheckSecurity(workdir)
		if err != nil {
			fmt.Fprintf(stderr, "bsq acorn check %s: %v\n", checkName, err)
			return 1
		}
		if *jsonFlag {
			return writeLineCheckJSON(checkName, workdir, diags, stdout, stderr)
		}
	case "architect", "software-architect":
		diags, err = acorn.CheckArchitect(workdir)
		if err != nil {
			fmt.Fprintf(stderr, "bsq acorn check %s: %v\n", checkName, err)
			return 1
		}
		if *jsonFlag {
			return writeLineCheckJSON(checkName, workdir, diags, stdout, stderr)
		}
	case "qa-engineer":
		diags, err = acorn.CheckQAEngineer(workdir)
		if err != nil {
			fmt.Fprintf(stderr, "bsq acorn check %s: %v\n", checkName, err)
			return 1
		}
		if *jsonFlag {
			return writeLineCheckJSON(checkName, workdir, diags, stdout, stderr)
		}
	case "technical-writer":
		diags, err = acorn.CheckTechnicalWriter(workdir)
		if err != nil {
			fmt.Fprintf(stderr, "bsq acorn check %s: %v\n", checkName, err)
			return 1
		}
		if *jsonFlag {
			return writeLineCheckJSON(checkName, workdir, diags, stdout, stderr)
		}
	case "proof":
		diags, err = acorn.CheckProof(workdir)
		if err != nil {
			fmt.Fprintf(stderr, "bsq acorn check %s: %v\n", checkName, err)
			return 1
		}
		if *jsonFlag {
			return writeLineCheckJSON(checkName, workdir, diags, stdout, stderr)
		}
	case "studio-density":
		diags, err = acorn.CheckStudioDensity(workdir)
	case "studio-overflow":
		previewURL := resolveStudioOverflowURL(*urlFlag, os.Getenv)
		diags, err = acorn.CheckStudioOverflow(workdir, previewURL, exec.LookPath)
	case "web-designer":
		return runWebDesignerCheckCmd(workdir, *urlFlag, *jsonFlag, stdout, stderr)
	case "visual-reviewer":
		return runVisualReviewerCheckCmd(workdir, *urlFlag, *cmdFlag, *outFlag, *skipPlaywrightFlag, *jsonFlag, stdout, stderr)
	case "hostmaster":
		return runHostmasterCheckCmd(workdir, *jsonFlag, stdout, stderr)
	case "web-agency":
		return runWebAgencyCheckCmd(workdir, *urlFlag, *jsonFlag, stdout, stderr)
	case "devops":
		diags, err = acorn.CheckDevOps(workdir)
		if err != nil {
			fmt.Fprintf(stderr, "bsq acorn check %s: %v\n", checkName, err)
			return 1
		}
		if *jsonFlag {
			return writeLineCheckJSON(checkName, workdir, diags, stdout, stderr)
		}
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

type lineCheckJSONReport struct {
	Check       string   `json:"check"`
	Workdir     string   `json:"workdir"`
	Passed      bool     `json:"passed"`
	Diagnostics []string `json:"diagnostics"`
}

func writeLineCheckJSON(checkName, workdir string, diags []string, stdout, stderr io.Writer) int {
	if diags == nil {
		diags = []string{}
	}
	report := lineCheckJSONReport{
		Check:       checkName,
		Workdir:     workdir,
		Passed:      len(diags) == 0,
		Diagnostics: diags,
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(stderr, "bsq acorn check %s: encode json: %v\n", checkName, err)
		return 1
	}
	if !report.Passed {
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
	for _, key := range []string{"BSQ_PORT_HTTP"} {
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

func runWebDesignerCheckCmd(workdir, previewURL string, jsonOut bool, stdout, stderr io.Writer) int {
	report, err := acorn.CheckWebDesigner(workdir, acorn.WebAgencyCheckOptions{
		PreviewURL: strings.TrimSpace(previewURL),
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn check web-designer: %v\n", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bsq acorn check web-designer: encode json: %v\n", err)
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

func runVisualReviewerCheckCmd(workdir, previewURL, previewCmd, outDir string, skipPlaywright, jsonOut bool, stdout, stderr io.Writer) int {
	report, err := acorn.CheckVisualReviewer(workdir, acorn.VisualReviewerCheckOptions{
		PreviewURL:     strings.TrimSpace(previewURL),
		PreviewCommand: strings.TrimSpace(previewCmd),
		OutDir:         strings.TrimSpace(outDir),
		SkipPlaywright: skipPlaywright,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn check visual-reviewer: %v\n", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bsq acorn check visual-reviewer: encode json: %v\n", err)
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
	for _, art := range report.Artifacts {
		fmt.Fprintf(stdout, "artifact: %s\n", art)
	}
	if report.PlaywrightSkipped && report.SkipReason != "" {
		fmt.Fprintf(stdout, "playwright: skipped (%s)\n", report.SkipReason)
	}
	if !report.Passed {
		return 1
	}
	return 0
}

// parseFlagsMixed parses flags even when positional arguments appear before flags.
func parseFlagsMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	remaining := args
	for len(remaining) > 0 {
		if remaining[0] == "--" {
			positional = append(positional, remaining[1:]...)
			break
		}
		if err := fs.Parse(remaining); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		consumed := len(remaining) - fs.NArg()
		if consumed > 0 && remaining[consumed-1] == "--" {
			positional = append(positional, fs.Args()...)
			break
		}
		positional = append(positional, fs.Arg(0))
		remaining = fs.Args()[1:]
	}
	return positional, nil
}

func acornInstallUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: bsq acorn install <git-url|local-path> [--force] [--json]")
}

func runAcornInstallCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	forceFlag := fs.Bool("force", false, "overwrite an existing user-tier Acorn cartridge")
	jsonFlag := fs.Bool("json", false, "output JSON install result")
	fs.Usage = func() { acornInstallUsage(stdout) }

	positional, err := parseFlagsMixed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "bsq acorn install: requires <git-url|local-path>")
		acornInstallUsage(stderr)
		return 2
	}
	source := strings.TrimSpace(positional[0])

	ctx, cancel := context.WithTimeout(context.Background(), acornInstallTimeout)
	defer cancel()

	res, err := acorn.Install(ctx, source, acorn.InstallOptions{
		Force:  *forceFlag,
		Getenv: os.Getenv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn install: %v\n", err)
		return 1
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintf(stderr, "bsq acorn install: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	version := strings.TrimSpace(res.Version)
	if version == "" {
		version = "-"
	}
	fmt.Fprintf(stdout, "Installed Acorn: %s (version: %s)\n", res.Name, version)
	if res.Ref != "" {
		fmt.Fprintf(stdout, "Source:          %s (@%s)\n", res.Source, res.Ref)
	} else {
		fmt.Fprintf(stdout, "Source:          %s\n", res.Source)
	}
	fmt.Fprintf(stdout, "Install Path:    %s\n", res.InstallDir)
	fmt.Fprintf(stdout, "Verified:        %d personas, %d skills\n", res.Report.PersonaCount, res.Report.SkillCount)
	return 0
}

func acornRemoveUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: bsq acorn remove <name> [--json]")
}

type acornRemoveView struct {
	Name        string `json:"name"`
	RemovedPath string `json:"removed_path"`
}

func runAcornRemoveCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonFlag := fs.Bool("json", false, "output JSON removal result")
	fs.Usage = func() { acornRemoveUsage(stdout) }

	positional, err := parseFlagsMixed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "bsq acorn remove: requires <name>")
		acornRemoveUsage(stderr)
		return 2
	}
	name := strings.TrimSpace(positional[0])

	removedPath, err := acorn.Remove(name, acorn.InstallOptions{
		Getenv: os.Getenv,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn remove: %v\n", err)
		return 1
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(acornRemoveView{
			Name:        name,
			RemovedPath: removedPath,
		}); err != nil {
			fmt.Fprintf(stderr, "bsq acorn remove: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(stdout, "Removed user Acorn %q (%s)\n", name, removedPath)
	return 0
}

func acornVerifyUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: bsq acorn verify <name|path> [--org-pack <dir>] [--json]")
}

func runAcornVerifyCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	orgPackFlag := fs.String("org-pack", "", "optional organisation pack directory (defaults to BSQ_ORG_PACK_DIR)")
	jsonFlag := fs.Bool("json", false, "output JSON verification report")
	fs.Usage = func() { acornVerifyUsage(stdout) }

	positional, err := parseFlagsMixed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "bsq acorn verify: requires <name|path>")
		acornVerifyUsage(stderr)
		return 2
	}
	target := strings.TrimSpace(positional[0])

	var report acorn.VerifyReport
	if isVerifyPathTarget(target) {
		report, err = acorn.VerifyPath(expandLeadingTilde(target))
	} else {
		orgPackDir := bsq.ResolveOrgPackDir(strings.TrimSpace(*orgPackFlag), ".", os.Getenv)
		report, err = acorn.VerifyInstalled(target, acorn.LoadOptions{
			OrgPackDir: orgPackDir,
			Getenv:     os.Getenv,
		})
	}
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn verify: %v\n", err)
		return 1
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			fmt.Fprintf(stderr, "bsq acorn verify: encode json: %v\n", err)
			return 1
		}
		if !report.Passed {
			return 1
		}
		return 0
	}

	name := strings.TrimSpace(report.Name)
	if name == "" {
		name = "-"
	}
	fmt.Fprintf(stdout, "Name:      %s\n", name)
	if report.Version != "" {
		fmt.Fprintf(stdout, "Version:   %s\n", report.Version)
	}
	if report.Source != "" {
		fmt.Fprintf(stdout, "Source:    %s\n", formatSourceTier(report.Source))
	}
	fmt.Fprintf(stdout, "Path:      %s\n", report.Path)
	status := "PASSED"
	if !report.Passed {
		status = "FAILED"
	}
	fmt.Fprintf(stdout, "Status:    %s\n", status)
	fmt.Fprintf(stdout, "Personas:  %d\n", report.PersonaCount)
	fmt.Fprintf(stdout, "Skills:    %d\n", report.SkillCount)
	if len(report.Issues) > 0 {
		fmt.Fprintln(stdout, "Findings:")
		for _, iss := range report.Issues {
			if iss.Path != "" {
				fmt.Fprintf(stdout, "  - [%s] %s (%s): %s\n", iss.Severity, iss.Code, iss.Path, iss.Message)
			} else {
				fmt.Fprintf(stdout, "  - [%s] %s: %s\n", iss.Severity, iss.Code, iss.Message)
			}
		}
	}
	if !report.Passed {
		return 1
	}
	return 0
}

func isVerifyPathTarget(arg string) bool {
	if strings.HasPrefix(arg, ".") || strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "~") {
		return true
	}
	if strings.ContainsAny(arg, `/\`) {
		return true
	}
	info, err := os.Stat(arg)
	return err == nil && info.IsDir()
}

func expandLeadingTilde(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return p
		}
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

type acornInitResult struct {
	Name   string             `json:"name"`
	Tier   int                `json:"tier"`
	Mode   acorn.ArtifactMode `json:"mode"`
	Dir    string             `json:"dir"`
	Report acorn.VerifyReport `json:"report"`
}

func runAcornInitCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("acorn init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirFlag := fs.String("dir", "", "target directory for the new Acorn cartridge (defaults to ./<name>)")
	modeFlag := fs.String("mode", string(acorn.ArtifactModeCode), "artifact mode (code, document, or proof)")
	tierFlag := fs.Int("tier", acorn.TierCustom, "acorn tier (1..4, default 4)")
	jsonFlag := fs.Bool("json", false, "output JSON")

	positional, err := parseFlagsMixed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "bsq acorn init: requires <name> [--dir <path>] [--mode code|document|proof] [--tier 4] [--json]")
		return 2
	}
	name := strings.TrimSpace(positional[0])
	if err := acorn.ValidateName(name); err != nil {
		fmt.Fprintf(stderr, "bsq acorn init: %v\n", err)
		return 2
	}

	mode := acorn.ArtifactMode(strings.TrimSpace(*modeFlag))
	switch mode {
	case acorn.ArtifactModeCode, acorn.ArtifactModeDocument, acorn.ArtifactModeProof:
	default:
		fmt.Fprintf(stderr, "bsq acorn init: invalid --mode %q (must be code, document, or proof)\n", *modeFlag)
		return 2
	}

	if *tierFlag < acorn.TierCore || *tierFlag > acorn.TierCustom {
		fmt.Fprintf(stderr, "bsq acorn init: invalid --tier %d (must be between 1 and 4)\n", *tierFlag)
		return 2
	}

	targetDir := strings.TrimSpace(*dirFlag)
	if targetDir == "" {
		targetDir = filepath.Join(".", name)
	}
	targetDir = expandLeadingTilde(targetDir)
	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn init: resolve dir: %v\n", err)
		return 1
	}
	if _, err := os.Stat(filepath.Join(absTarget, "acorn.json")); err == nil {
		fmt.Fprintf(stderr, "bsq acorn init: %s already contains acorn.json\n", absTarget)
		return 1
	}

	if err := scaffoldAcornCartridge(absTarget, name, mode, *tierFlag); err != nil {
		fmt.Fprintf(stderr, "bsq acorn init: %v\n", err)
		return 1
	}

	report, err := acorn.VerifyPath(absTarget)
	if err != nil {
		fmt.Fprintf(stderr, "bsq acorn init: verify %s: %v\n", absTarget, err)
		return 1
	}
	if !report.Passed {
		fmt.Fprintf(stderr, "bsq acorn init: scaffolded cartridge failed verification: %+v\n", report.Issues)
		return 1
	}

	if *jsonFlag {
		res := acornInitResult{
			Name:   name,
			Tier:   *tierFlag,
			Mode:   mode,
			Dir:    absTarget,
			Report: report,
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintf(stderr, "bsq acorn init: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(stdout, "Initialised Tier %d Acorn %q (%s) at %s\n", *tierFlag, name, mode, absTarget)
	fmt.Fprintf(stdout, "Verified: %d personas, %d skill(s)\n", report.PersonaCount, report.SkillCount)
	fmt.Fprintf(stdout, "Next: bsq acorn install %s\n", absTarget)
	return 0
}

func scaffoldAcornCartridge(dir string, name string, mode acorn.ArtifactMode, tier int) error {
	for _, sub := range []string{
		dir,
		filepath.Join(dir, "personas"),
		filepath.Join(dir, "skills", name),
	} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return fmt.Errorf("create dir %s: %w", sub, err)
		}
	}

	revertCheck := mode == acorn.ArtifactModeCode
	manifest := acorn.Manifest{
		Name:         name,
		Version:      "0.1.0",
		Tier:         tier,
		Description:  fmt.Sprintf("Custom %s Acorn cartridge (%s mode).", name, mode),
		ArtifactMode: mode,
		GrantDefaults: acorn.GrantDefaults{
			ReadOnlyRepo:     false,
			AllowWebResearch: false,
		},
		Verify: acorn.VerifyConfig{
			RevertCheck: &revertCheck,
		},
	}
	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal acorn.json: %w", err)
	}
	rawManifest = append(rawManifest, '\n')
	if err := os.WriteFile(filepath.Join(dir, "acorn.json"), rawManifest, 0o644); err != nil {
		return fmt.Errorf("write acorn.json: %w", err)
	}

	files := map[string]string{
		filepath.Join(dir, "personas", "cos.md"):       fmt.Sprintf("# %s Lead (`cos`)\n\nTranslate user goals into crisp requirements, constraints, and acceptance criteria for `--acorn %s`.\n", name, name),
		filepath.Join(dir, "personas", "cto.md"):       fmt.Sprintf("# %s Architect (`cto`)\n\nDecompose work into focused builder PRs, enforce domain standards, and delegate cold review to Critics.\n", name),
		filepath.Join(dir, "personas", "builder.md"):   fmt.Sprintf("# %s Builder (`builder`)\n\nImplement assigned tasks within owned file globs and run verification checks before opening a PR.\n", name),
		filepath.Join(dir, "personas", "critic.md"):    fmt.Sprintf("# %s Critic (`critic`)\n\nReview PRs cold against `critic-rubric.md`, classifying findings as `BLOCKING` or `ADVISORY`.\n", name),
		filepath.Join(dir, "critic-rubric.md"):         fmt.Sprintf("# Critic Rubric (`%s`)\n\n## BLOCKING\n1. Fails domain correctness, security, or verification checks.\n\n## ADVISORY\n1. Non-blocking clarity or style improvements.\n", name),
		filepath.Join(dir, "skills", name, "SKILL.md"): fmt.Sprintf("---\nname: %s\ndescription: Domain workflow and verification standards for the %s Acorn.\n---\n\n# %s Workflow\n\nDocument domain rules, verification commands, and output contracts here.\n", name, name, name),
	}
	for p, content := range files {
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", p, err)
		}
	}
	return nil
}
