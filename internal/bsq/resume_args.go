package bsq

import (
	"time"
)

// BuildDashResumeArgv constructs the OSC 7577 resume argv for `bsq dash`.
// Rex matches the reported argv strictly against `resume.trust.bordersquirrel`'s
// `command = { "bsq", { "dash", "fleet", "issues", "prs", "tests" } }` and automatically
// merges allowed flags (including `--yolo`) from the process's live launch
// command line.
func BuildDashResumeArgv(
	bin, session string,
	backend Backend,
	brainDir, claudeDir, workdir string,
	lookback time.Duration,
	sinceNow bool,
	interval time.Duration,
	blinktOn bool,
	blinktAddr string,
	quotaInterval time.Duration,
) []string {
	return []string{"bsq", "dash"}
}

// BuildPRsResumeArgv constructs the OSC 7577 resume argv for `bsq prs`.
// Rex merges `--interval` and repeatable `--repo` flags from the live launch
// command line via `resume.trust.bordersquirrel`.
func BuildPRsResumeArgv(bin string, interval time.Duration, repos []string) []string {
	return []string{"bsq", "prs"}
}

// BuildIssuesResumeArgv constructs the OSC 7577 resume argv for `bsq issues`.
// Rex merges `--poll`, `--limit`, `--project`, `--repo`, and `--all-repos` flags
// from the live launch command line via `resume.trust.bordersquirrel`.
func BuildIssuesResumeArgv(bin string, poll time.Duration, project string, repos []string, allRepos bool) []string {
	return []string{"bsq", "issues"}
}

// BuildTestsResumeArgv constructs the OSC 7577 resume argv for `bsq tests`.
// Rex merges `--workdir`, `--cmd`, `--poll`, and `--timeout` flags from the live
// launch command line via `resume.trust.bordersquirrel`.
func BuildTestsResumeArgv(bin, workdir, cmdOverride string, poll, timeout time.Duration) []string {
	return []string{"bsq", "tests"}
}
