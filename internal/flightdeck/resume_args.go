package flightdeck

import (
	"time"
)

// BuildDashResumeArgv constructs the OSC 7577 resume argv for `flightdeck dash`,
// preserving active flags and omitting `--once`.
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
	if bin == "" {
		bin = "flightdeck"
	}
	argv := []string{bin, "dash"}
	if session != "" {
		argv = append(argv, "--session", session)
	}
	if backend != "" {
		argv = append(argv, "--backend", string(backend))
	}
	if brainDir != "" {
		argv = append(argv, "--brain", brainDir)
	}
	if claudeDir != "" {
		argv = append(argv, "--claude-dir", claudeDir)
	}
	if workdir != "" {
		argv = append(argv, "--workdir", workdir)
	}
	if lookback >= 0 {
		argv = append(argv, "--lookback", lookback.String())
	}
	if sinceNow {
		argv = append(argv, "--since-now")
	}
	if interval > 0 {
		argv = append(argv, "--interval", interval.String())
	}
	if blinktOn {
		argv = append(argv, "--blinkt")
	} else {
		argv = append(argv, "--blinkt=false")
	}
	if blinktAddr != "" {
		argv = append(argv, "--blinkt-addr", blinktAddr)
	}
	if quotaInterval >= 0 {
		argv = append(argv, "--quota-interval", quotaInterval.String())
	}
	return argv
}

// BuildPRsResumeArgv constructs the OSC 7577 resume argv for `flightdeck prs`,
// using repeatable `--repo` flags instead of positional arguments so Rex's
// `resume.trust` rules preserve every repository.
func BuildPRsResumeArgv(bin string, interval time.Duration, repos []string) []string {
	if bin == "" {
		bin = "flightdeck"
	}
	argv := []string{bin, "prs"}
	if interval > 0 {
		argv = append(argv, "--interval", interval.String())
	}
	for _, r := range repos {
		if r != "" {
			argv = append(argv, "--repo", r)
		}
	}
	return argv
}

// BuildTestsResumeArgv constructs the OSC 7577 resume argv for `flightdeck tests`,
// using `--workdir` instead of a positional argument so Rex's `resume.trust`
// rules preserve the target directory.
func BuildTestsResumeArgv(bin, workdir, cmdOverride string, poll, timeout time.Duration) []string {
	if bin == "" {
		bin = "flightdeck"
	}
	argv := []string{bin, "tests"}
	if workdir != "" {
		argv = append(argv, "--workdir", workdir)
	}
	if cmdOverride != "" {
		argv = append(argv, "--cmd", cmdOverride)
	}
	if poll > 0 {
		argv = append(argv, "--poll", poll.String())
	}
	if timeout > 0 {
		argv = append(argv, "--timeout", timeout.String())
	}
	return argv
}
