package policy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/semver"
)

// SemVerRepoState captures the repository state needed to validate a release tag or release creation.
type SemVerRepoState struct {
	Branch       string
	Dirty        bool
	LatestTag    string
	CommitsSince []semver.Commit
}

// SemVerProber inspects a git repository for SemVer enforcement.
type SemVerProber interface {
	ProbeRepo(workdir string) (SemVerRepoState, error)
}

// DefaultSemVerProber probes a git repository on disk using git CLI.
type DefaultSemVerProber struct {
	Timeout time.Duration
}

// ProbeRepo inspects branch, cleanliness, latest SemVer tag on main, and commits since that tag.
func (p DefaultSemVerProber) ProbeRepo(workdir string) (SemVerRepoState, error) {
	if strings.TrimSpace(workdir) == "" {
		workdir = "."
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	branch, err := bsq.RunGitOutput(ctx, workdir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return SemVerRepoState{}, fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	statusOut, err := bsq.RunGitOutput(ctx, workdir, "status", "--porcelain")
	if err != nil {
		return SemVerRepoState{}, fmt.Errorf("git status: %w", err)
	}

	tagOut, err := bsq.RunGitOutput(ctx, workdir, "tag", "--merged", "main")
	if err != nil {
		// Fallback if 'main' branch ref does not exist (e.g. non-main repo).
		tagOut, _ = bsq.RunGitOutput(ctx, workdir, "tag", "--list")
	}

	var bestTag semver.Version
	hasBest := false
	for _, line := range strings.Split(tagOut, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		v, parseErr := semver.Parse(t)
		if parseErr != nil {
			continue
		}
		if !hasBest || v.Compare(bestTag) > 0 {
			bestTag = v
			hasBest = true
		}
	}

	var latestTag string
	logRange := "HEAD"
	if hasBest {
		latestTag = bestTag.String()
		logRange = latestTag + "..HEAD"
	}

	logOut, err := bsq.RunGitOutput(ctx, workdir, "log", logRange, "--format=%H%x1f%s%x1f%b%x1e")
	if err != nil {
		return SemVerRepoState{}, fmt.Errorf("git log %s: %w", logRange, err)
	}

	return SemVerRepoState{
		Branch:       strings.TrimSpace(branch),
		Dirty:        strings.TrimSpace(statusOut) != "",
		LatestTag:    latestTag,
		CommitsSince: parseGitLogRecords(logOut),
	}, nil
}

func parseGitLogRecords(out string) []semver.Commit {
	var commits []semver.Commit
	for _, rec := range strings.Split(out, "\x1e") {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		parts := strings.SplitN(rec, "\x1f", 3)
		if len(parts) < 2 {
			continue
		}
		var body string
		if len(parts) == 3 {
			body = strings.TrimSpace(parts[2])
		}
		commits = append(commits, semver.Commit{
			Hash:    strings.TrimSpace(parts[0]),
			Subject: strings.TrimSpace(parts[1]),
			Body:    body,
		})
	}
	return commits
}

var gitGlobalValueFlags = []string{"-C", "--git-dir", "--work-tree", "-c", "--namespace", "--exec-path", "--super-prefix"}
var gitTagReadOnlyFlags = []string{"-l", "--list", "-v", "--verify", "-d", "--delete", "-h", "--help"}
var gitTagValueFlags = []string{
	"-m", "--message", "-F", "--file", "-u", "--local-user", "--cleanup",
	"-n", "--contains", "--no-contains", "--merged", "--no-merged",
	"--points-at", "--sort", "--format", "--color", "--column",
}
var ghReleaseCreateValueFlags = []string{
	"-t", "--title", "-n", "--notes", "-F", "--notes-file",
	"--target", "--discussion-category", "--notes-start-tag",
	"-R", "--repo", "--assets-from",
}

// ExtractReleaseTagTarget inspects a parsed ShellCommand and returns the target tag
// if the command creates a git tag or GitHub release. Read-only `git tag` / `git tag -l`
// and unrelated commands return ("", false, nil).
func ExtractReleaseTagTarget(cmd ShellCommand) (tag string, isReleaseCmd bool, err error) {
	if len(cmd.Args) == 0 {
		return "", false, nil
	}
	if ghArgs, ok := ghArgsFromCommand(cmd.Args); ok {
		if len(ghArgs) >= 3 && ghArgs[1] == "release" && ghArgs[2] == "create" {
			return extractGHReleaseCreateTag(ghArgs[3:])
		}
		return "", false, nil
	}
	if filepath.Base(cmd.Args[0]) != "git" {
		return "", false, nil
	}
	subIdx := findGitSubcommandIndex(cmd.Args[1:])
	if subIdx < 0 {
		return "", false, nil
	}
	rest := cmd.Args[1+subIdx:]
	if rest[0] != "tag" {
		return "", false, nil
	}
	return extractGitTagTarget(rest[1:])
}

func findGitSubcommandIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		}
		if slices.Contains(gitGlobalValueFlags, a) {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return i
	}
	return -1
}

func extractGitTagTarget(args []string) (string, bool, error) {
	if len(args) == 0 {
		return "", false, nil
	}
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if slices.Contains(gitTagReadOnlyFlags, a) || strings.HasPrefix(a, "--list=") {
			return "", false, nil
		}
		if slices.Contains(gitTagValueFlags, a) {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			// Handle attached short flags like -m"msg" or -n10
			if strings.HasPrefix(a, "-m") || strings.HasPrefix(a, "-F") || strings.HasPrefix(a, "-u") || strings.HasPrefix(a, "-n") {
				continue
			}
			if strings.Contains(a, "=") {
				continue
			}
			continue
		}
		positional = append(positional, a)
	}
	if len(positional) == 0 {
		return "", false, nil
	}
	return positional[0], true, nil
}

func extractGHReleaseCreateTag(args []string) (string, bool, error) {
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-h" || a == "--help" {
			return "", false, nil
		}
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if slices.Contains(ghReleaseCreateValueFlags, a) {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		positional = append(positional, a)
	}
	if len(positional) == 0 {
		return "", true, errors.New("gh release create requires a tag argument")
	}
	return positional[0], true, nil
}

// CheckSemVerShellCommand validates a single parsed shell command against the SemVer guard.
func CheckSemVerShellCommand(cmd ShellCommand, workdir, overrideReason string, prober SemVerProber) error {
	tag, isRelease, err := ExtractReleaseTagTarget(cmd)
	if err != nil {
		return err
	}
	if !isRelease {
		return nil
	}
	target, err := semver.Parse(tag)
	if err != nil {
		return fmt.Errorf("release tag %q blocked: %w", tag, err)
	}
	if prober == nil {
		prober = DefaultSemVerProber{}
	}
	state, err := prober.ProbeRepo(workdir)
	if err != nil {
		return fmt.Errorf("semver guard failed closed: %w", err)
	}
	if strings.TrimSpace(state.Branch) != "main" {
		return fmt.Errorf("release tag %s blocked: HEAD must be on 'main' (currently on %q)", target, state.Branch)
	}
	if state.Dirty {
		return fmt.Errorf("release tag %s blocked: working tree is dirty (commit or stash changes first)", target)
	}
	if strings.TrimSpace(state.LatestTag) != "" {
		latest, parseErr := semver.Parse(state.LatestTag)
		if parseErr != nil {
			return fmt.Errorf("semver guard failed closed: invalid latest tag %q: %w", state.LatestTag, parseErr)
		}
		if target.Compare(latest) <= 0 {
			return fmt.Errorf("release tag %s blocked: must be monotonically greater than latest SemVer tag %s on main", target, latest)
		}
		minBump, _ := semver.ComputeMinimumBump(state.CommitsSince)
		if bumpErr := semver.SatisfiesBump(true, latest, target, minBump); bumpErr != nil {
			if strings.TrimSpace(overrideReason) == "" {
				return fmt.Errorf("release tag %s blocked: %w (set BSQ_SEMVER_OVERRIDE_REASON with an explanation to override)", target, bumpErr)
			}
		}
	}
	return nil
}

// EvaluateSemVerGuard evaluates a raw tool invocation for SemVer release tag / gh release create safety.
func EvaluateSemVerGuard(toolName string, args map[string]any, workdir, overrideReason string, prober SemVerProber) PolicyDecision {
	act := NormaliseToolCall(toolName, args)
	if act.Kind != ActionShellExec {
		return allowDecision()
	}
	prog, err := LexShell(act.Command)
	if err != nil {
		return denyDecision(fmt.Sprintf("shell command parse failed: %v", err))
	}
	for _, cmd := range prog.AllCommands() {
		if err := CheckSemVerShellCommand(cmd, workdir, overrideReason, prober); err != nil {
			return denyDecision(err.Error())
		}
	}
	return allowDecision()
}
