package flightdeck

import (
	"time"
)

// BuildDashResumeArgv constructs the OSC 7577 resume argv for `flightdeck dash`.
// Rex matches the reported argv strictly against `resume.trust.flightdeck`'s
// `command = { "flightdeck", { "dash", "prs", "tests" } }` and automatically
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
	return []string{"flightdeck", "dash"}
}

// BuildPRsResumeArgv constructs the OSC 7577 resume argv for `flightdeck prs`.
// Rex merges `--interval` and repeatable `--repo` flags from the live launch
// command line via `resume.trust.flightdeck`.
func BuildPRsResumeArgv(bin string, interval time.Duration, repos []string) []string {
	return []string{"flightdeck", "prs"}
}

// BuildIssuesResumeArgv constructs the OSC 7577 resume argv for `flightdeck issues`.
// Rex merges `--poll`, `--limit`, `--project`, `--repo`, and `--all-repos` flags
// from the live launch command line via `resume.trust.flightdeck`.
func BuildIssuesResumeArgv(bin string, poll time.Duration, project string, repos []string, allRepos bool) []string {
	return []string{"flightdeck", "issues"}
}

// BuildTestsResumeArgv constructs the OSC 7577 resume argv for `flightdeck tests`.
// Rex merges `--workdir`, `--cmd`, `--poll`, and `--timeout` flags from the live
// launch command line via `resume.trust.flightdeck`.
func BuildTestsResumeArgv(bin, workdir, cmdOverride string, poll, timeout time.Duration) []string {
	return []string{"flightdeck", "tests"}
}
