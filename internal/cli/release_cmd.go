package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/semver"
)

type releaseCmdDeps struct {
	prober     policy.SemVerProber
	ciChecker  func(ctx context.Context, dir string) error
	tagCreator func(ctx context.Context, dir, version, message string) error
	ghReleaser func(ctx context.Context, dir, version string) error
}

// ReleaseNextReport is the structured output of `bsq release next`.
type ReleaseNextReport struct {
	LatestTag         string          `json:"latest_tag"`
	NextVersion       string          `json:"next_version"`
	BumpLevel         string          `json:"bump_level"`
	Branch            string          `json:"branch"`
	Dirty             bool            `json:"dirty"`
	QualifyingCommits []semver.Commit `json:"qualifying_commits"`
}

// ReleaseCheckFailure describes a single failed release gate check.
type ReleaseCheckFailure struct {
	Check   string `json:"check"`
	Message string `json:"message"`
}

// ReleaseCheckReport is the structured output of `bsq release check`.
type ReleaseCheckReport struct {
	OK             bool                  `json:"ok"`
	Version        string                `json:"version"`
	LatestTag      string                `json:"latest_tag"`
	MinimumBump    string                `json:"minimum_bump"`
	OverrideReason string                `json:"override_reason,omitempty"`
	Failures       []ReleaseCheckFailure `json:"failures,omitempty"`
}

func releaseUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq release <subcommand> [flags]

Subcommands:
  next   Compute the minimum legal next SemVer from Conventional Commits since the last tag
  check  Validate SemVer format, monotonicity, clean main, bump, CHANGELOG.md, and green CI
  cut    Run full release check gate, create annotated git tag, and create GitHub Release`)
}

func runReleaseCmd(args []string, stdout, stderr io.Writer) int {
	return runReleaseCmdWithDeps(args, stdout, stderr, releaseCmdDeps{})
}

func runReleaseCmdWithDeps(args []string, stdout, stderr io.Writer, deps releaseCmdDeps) int {
	stdout, stderr = defaultStdio(stdout, stderr)
	if len(args) == 0 {
		releaseUsage(stderr)
		return 2
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "help", "-h", "--help":
		releaseUsage(stdout)
		return 0
	case "next":
		return runReleaseNext(rest, stdout, stderr, deps)
	case "check":
		return runReleaseCheck(rest, stdout, stderr, deps)
	case "cut":
		return runReleaseCut(rest, stdout, stderr, deps)
	default:
		fmt.Fprintf(stderr, "bsq release: unknown subcommand %q\n", sub)
		releaseUsage(stderr)
		return 2
	}
}

func resolveReleaseDeps(deps releaseCmdDeps) releaseCmdDeps {
	if deps.prober == nil {
		deps.prober = policy.DefaultSemVerProber{}
	}
	if deps.ciChecker == nil {
		deps.ciChecker = defaultReleaseCIChecker
	}
	if deps.tagCreator == nil {
		deps.tagCreator = defaultReleaseTagCreator
	}
	if deps.ghReleaser == nil {
		deps.ghReleaser = defaultReleaseGHReleaser
	}
	return deps
}

func runReleaseNext(args []string, stdout, stderr io.Writer, deps releaseCmdDeps) int {
	deps = resolveReleaseDeps(deps)
	fs := newFlagSet("release next", stderr)
	dirFlag := fs.String("dir", ".", "repository directory")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}

	dir := strings.TrimSpace(*dirFlag)
	if dir == "" {
		dir = "."
	}
	state, err := deps.prober.ProbeRepo(dir)
	if err != nil {
		return errExit(stderr, "bsq release next", err)
	}

	bump, qualifying := semver.ComputeMinimumBump(state.CommitsSince)
	baseVer := semver.Version{Major: 0, Minor: 0, Patch: 0}
	if strings.TrimSpace(state.LatestTag) != "" {
		parsed, parseErr := semver.Parse(state.LatestTag)
		if parseErr != nil {
			return errExit(stderr, "bsq release next", parseErr)
		}
		baseVer = parsed
	}
	nextVer := semver.NextVersion(baseVer, bump)
	if bump == semver.BumpNone {
		nextVer = baseVer
	}

	report := ReleaseNextReport{
		LatestTag:         state.LatestTag,
		NextVersion:       nextVer.String(),
		BumpLevel:         string(bump),
		Branch:            state.Branch,
		Dirty:             state.Dirty,
		QualifyingCommits: qualifying,
	}
	if *jsonFlag {
		return writeJSON(stdout, stderr, "bsq release next", report)
	}

	latestDisplay := report.LatestTag
	if latestDisplay == "" {
		latestDisplay = "(none)"
	}
	fmt.Fprintf(stdout, "Latest tag:   %s\n", latestDisplay)
	fmt.Fprintf(stdout, "Bump level:   %s\n", report.BumpLevel)
	fmt.Fprintf(stdout, "Next version: %s\n", report.NextVersion)
	if len(qualifying) > 0 {
		fmt.Fprintf(stdout, "Qualifying commits (%d):\n", len(qualifying))
		for _, c := range qualifying {
			shortHash := c.Hash
			if len(shortHash) > 7 {
				shortHash = shortHash[:7]
			}
			fmt.Fprintf(stdout, "  - %s %s\n", shortHash, c.Subject)
		}
	}
	return 0
}

func runReleaseCheck(args []string, stdout, stderr io.Writer, deps releaseCmdDeps) int {
	deps = resolveReleaseDeps(deps)
	fs := newFlagSet("release check", stderr)
	dirFlag := fs.String("dir", ".", "repository directory")
	skipCIFlag := fs.Bool("skip-ci", false, "skip CI green check")
	overrideFlag := fs.String("override-reason", "", "documented reason to override minimum Conventional Commit bump")
	jsonFlag := fs.Bool("json", false, "output JSON")
	pos, err := parseFlagsMixed(fs, args)
	if err != nil {
		return flagExitCode(err)
	}
	if len(pos) > 1 {
		fmt.Fprintln(stderr, "bsq release check: expected at most one version argument [vX.Y.Z]")
		return 2
	}

	dir := strings.TrimSpace(*dirFlag)
	if dir == "" {
		dir = "."
	}
	var targetArg string
	if len(pos) == 1 {
		targetArg = strings.TrimSpace(pos[0])
	}
	overrideReason := bsq.FirstNonEmpty(strings.TrimSpace(*overrideFlag), strings.TrimSpace(os.Getenv("BSQ_SEMVER_OVERRIDE_REASON")))

	report := evaluateReleaseCheck(context.Background(), dir, targetArg, *skipCIFlag, overrideReason, deps)
	if *jsonFlag {
		code := writeJSON(stdout, stderr, "bsq release check", report)
		if code != 0 {
			return code
		}
		if !report.OK {
			return 1
		}
		return 0
	}

	if report.OK {
		fmt.Fprintf(stdout, "Release check PASSED for %s (latest: %s, bump: %s)\n",
			report.Version, bsq.FirstNonEmpty(report.LatestTag, "(none)"), bsq.FirstNonEmpty(report.MinimumBump, "none"))
		return 0
	}
	fmt.Fprintf(stderr, "Release check FAILED for %s:\n", bsq.FirstNonEmpty(report.Version, "(unspecified)"))
	for _, f := range report.Failures {
		fmt.Fprintf(stderr, "  [%s] %s\n", f.Check, f.Message)
	}
	return 1
}

func evaluateReleaseCheck(ctx context.Context, dir, targetArg string, skipCI bool, overrideReason string, deps releaseCmdDeps) ReleaseCheckReport {
	report := ReleaseCheckReport{
		OK:             true,
		Version:        targetArg,
		OverrideReason: overrideReason,
	}
	addFail := func(check, msg string) {
		report.OK = false
		report.Failures = append(report.Failures, ReleaseCheckFailure{Check: check, Message: msg})
	}

	state, err := deps.prober.ProbeRepo(dir)
	if err != nil {
		addFail("git_probe", err.Error())
		return report
	}
	report.LatestTag = state.LatestTag

	minBump, _ := semver.ComputeMinimumBump(state.CommitsSince)
	report.MinimumBump = string(minBump)

	var latestVer semver.Version
	hasLatest := false
	if strings.TrimSpace(state.LatestTag) != "" {
		parsed, parseErr := semver.Parse(state.LatestTag)
		if parseErr != nil {
			addFail("latest_tag", fmt.Sprintf("invalid latest tag %q: %v", state.LatestTag, parseErr))
		} else {
			latestVer = parsed
			hasLatest = true
		}
	}

	if targetArg == "" {
		nextVer := semver.NextVersion(latestVer, minBump)
		targetArg = nextVer.String()
		report.Version = targetArg
	}

	targetVer, parseErr := semver.Parse(targetArg)
	if parseErr != nil {
		addFail("semver", parseErr.Error())
	} else {
		report.Version = targetVer.String()
	}

	if strings.TrimSpace(state.Branch) != "main" {
		addFail("clean_main", fmt.Sprintf("HEAD must be on 'main' (currently on %q)", state.Branch))
	}
	if state.Dirty {
		addFail("clean_main", "working tree is dirty (commit or stash changes first)")
	}

	if parseErr == nil && hasLatest {
		if targetVer.Compare(latestVer) <= 0 {
			addFail("monotonic", fmt.Sprintf("target %s is not monotonically greater than latest tag %s", targetVer, latestVer))
		} else if bumpErr := semver.SatisfiesBump(true, latestVer, targetVer, minBump); bumpErr != nil {
			if strings.TrimSpace(overrideReason) == "" {
				addFail("conventional_bump", bumpErr.Error())
			}
		}
	}

	if parseErr == nil {
		changelogPath := filepath.Join(dir, "CHANGELOG.md")
		if raw, readErr := os.ReadFile(changelogPath); readErr == nil {
			if clErr := semver.ValidateChangelogHeader(string(raw), targetVer.String()); clErr != nil {
				addFail("changelog", clErr.Error())
			}
		} else if !errors.Is(readErr, os.ErrNotExist) {
			addFail("changelog", fmt.Sprintf("read CHANGELOG.md: %v", readErr))
		}
	}

	if !skipCI {
		if ciErr := deps.ciChecker(ctx, dir); ciErr != nil {
			addFail("ci", ciErr.Error())
		}
	}

	return report
}

func runReleaseCut(args []string, stdout, stderr io.Writer, deps releaseCmdDeps) int {
	deps = resolveReleaseDeps(deps)
	fs := newFlagSet("release cut", stderr)
	dirFlag := fs.String("dir", ".", "repository directory")
	dryRunFlag := fs.Bool("dry-run", false, "validate and print actions without creating tag or GitHub release")
	skipCIFlag := fs.Bool("skip-ci", false, "skip CI green check")
	overrideFlag := fs.String("override-reason", "", "documented reason to override minimum Conventional Commit bump")
	noGHReleaseFlag := fs.Bool("no-gh-release", false, "create annotated git tag only without GitHub Release")
	pos, err := parseFlagsMixed(fs, args)
	if err != nil {
		return flagExitCode(err)
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "bsq release cut: requires exactly one version argument <vX.Y.Z>")
		return 2
	}

	dir := strings.TrimSpace(*dirFlag)
	if dir == "" {
		dir = "."
	}
	target := strings.TrimSpace(pos[0])
	overrideReason := bsq.FirstNonEmpty(strings.TrimSpace(*overrideFlag), strings.TrimSpace(os.Getenv("BSQ_SEMVER_OVERRIDE_REASON")))

	ctx := context.Background()
	report := evaluateReleaseCheck(ctx, dir, target, *skipCIFlag, overrideReason, deps)
	if !report.OK {
		fmt.Fprintf(stderr, "Release cut aborted — check gate failed for %s:\n", bsq.FirstNonEmpty(report.Version, target))
		for _, f := range report.Failures {
			fmt.Fprintf(stderr, "  [%s] %s\n", f.Check, f.Message)
		}
		return 1
	}

	if *dryRunFlag {
		fmt.Fprintf(stdout, "[dry-run] Release check passed for %s\n", report.Version)
		fmt.Fprintf(stdout, "[dry-run] Would create annotated git tag %s\n", report.Version)
		if !*noGHReleaseFlag {
			fmt.Fprintf(stdout, "[dry-run] Would run bsq gh release create %s --generate-notes\n", report.Version)
		}
		return 0
	}

	if err := deps.tagCreator(ctx, dir, report.Version, "Release "+report.Version); err != nil {
		return errExit(stderr, "bsq release cut", err)
	}
	fmt.Fprintf(stdout, "Created annotated git tag %s\n", report.Version)

	if !*noGHReleaseFlag {
		if err := deps.ghReleaser(ctx, dir, report.Version); err != nil {
			return errExit(stderr, "bsq release cut", err)
		}
		fmt.Fprintf(stdout, "Created GitHub Release %s\n", report.Version)
	}
	return 0
}

func defaultReleaseCIChecker(ctx context.Context, dir string) error {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "gh", "run", "list", "--branch", "main", "--limit", "1", "--json", "status,conclusion,name")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("gh run list failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	var runs []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		Name       string `json:"name"`
	}
	if err := json.Unmarshal(out, &runs); err != nil {
		return fmt.Errorf("parse gh run list output: %w", err)
	}
	if len(runs) == 0 {
		return errors.New("no CI runs found on main (pass --skip-ci to bypass)")
	}
	r := runs[0]
	if r.Status != "completed" || r.Conclusion != "success" {
		return fmt.Errorf("latest CI run %q on main is %s/%s (expected completed/success)", r.Name, r.Status, r.Conclusion)
	}
	return nil
}

func defaultReleaseTagCreator(ctx context.Context, dir, version, message string) error {
	_, err := bsq.RunGitOutput(ctx, dir, "tag", "-a", version, "-m", message)
	if err != nil {
		return fmt.Errorf("git tag -a %s: %w", version, err)
	}
	return nil
}

func defaultReleaseGHReleaser(ctx context.Context, dir, version string) error {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		exe = "bsq"
	}
	cmd := exec.CommandContext(ctx, exe, "gh", "release", "create", version, "--generate-notes")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("bsq gh release create %s: %v (%s)", version, err, strings.TrimSpace(string(out)))
	}
	return nil
}
