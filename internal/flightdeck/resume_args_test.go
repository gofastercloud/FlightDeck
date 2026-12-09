package flightdeck

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/FlightDeck/internal/rexosc"
)

func TestBuildDashResumeArgv(t *testing.T) {
	argv := BuildDashResumeArgv(
		"/usr/local/bin/flightdeck",
		"FD-App",
		BackendClaude,
		"/home/dave/.gemini/brain",
		"/home/dave/.claude",
		"/repo/app",
		45*time.Minute,
		true,
		2*time.Second,
		true,
		"http://127.0.0.1:8080",
		60*time.Second,
	)

	if !filepath.IsAbs(argv[0]) || argv[1] != "dash" {
		t.Fatalf("unexpected prefix: %v", argv[:2])
	}
	if slices.Contains(argv, "--once") {
		t.Fatalf("resume argv must not include --once: %v", argv)
	}
	for _, want := range []string{
		"--session", "FD-App",
		"--backend", "claude",
		"--brain", "/home/dave/.gemini/brain",
		"--claude-dir", "/home/dave/.claude",
		"--workdir", "/repo/app",
		"--lookback", "45m0s",
		"--since-now",
		"--interval", "2s",
		"--blinkt",
		"--blinkt-addr", "http://127.0.0.1:8080",
		"--quota-interval", "1m0s",
	} {
		if !slices.Contains(argv, want) {
			t.Fatalf("expected %q in %v", want, argv)
		}
	}

	if _, err := rexosc.FormatResume(rexosc.ResumeRecord{
		PID:  42,
		Time: time.Unix(1795543200, 0),
		Argv: argv,
		Cwd:  "/repo/app",
	}, "test-token"); err != nil {
		t.Fatalf("FormatResume rejected dash argv: %v", err)
	}
}

func TestBuildPRsResumeArgv(t *testing.T) {
	argv := BuildPRsResumeArgv("/usr/local/bin/flightdeck", 30*time.Second, []string{"owner/a", "owner/b"})
	want := []string{
		"/usr/local/bin/flightdeck", "prs",
		"--interval", "30s",
		"--repo", "owner/a",
		"--repo", "owner/b",
	}
	if !slices.Equal(argv, want) {
		t.Fatalf("got %v, want %v", argv, want)
	}
	if slices.Contains(argv, "--once") {
		t.Fatalf("resume argv must not include --once: %v", argv)
	}

	if _, err := rexosc.FormatResume(rexosc.ResumeRecord{
		PID:  42,
		Time: time.Unix(1795543200, 0),
		Argv: argv,
		Cwd:  "/repo/app",
	}, "test-token"); err != nil {
		t.Fatalf("FormatResume rejected prs argv: %v", err)
	}
}

func TestBuildTestsResumeArgv(t *testing.T) {
	argv := BuildTestsResumeArgv("/usr/local/bin/flightdeck", "/repo/app", "go test ./...", 3*time.Second, 3*time.Minute)
	want := []string{
		"/usr/local/bin/flightdeck", "tests",
		"--workdir", "/repo/app",
		"--cmd", "go test ./...",
		"--poll", "3s",
		"--timeout", "3m0s",
	}
	if !slices.Equal(argv, want) {
		t.Fatalf("got %v, want %v", argv, want)
	}
	if slices.Contains(argv, "--once") {
		t.Fatalf("resume argv must not include --once: %v", argv)
	}

	if _, err := rexosc.FormatResume(rexosc.ResumeRecord{
		PID:  42,
		Time: time.Unix(1795543200, 0),
		Argv: argv,
		Cwd:  "/repo/app",
	}, "test-token"); err != nil {
		t.Fatalf("FormatResume rejected tests argv: %v", err)
	}
}

func TestFlightDeckResumeTrustLua_CoversAllEmittedFlags(t *testing.T) {
	argvs := [][]string{
		BuildDashResumeArgv(
			"/usr/local/bin/flightdeck", "FD-App", BackendClaude,
			"/brain", "/claude", "/repo",
			60*time.Minute, true, 2*time.Second, false, "http://127.0.0.1:8080", 60*time.Second,
		),
		BuildPRsResumeArgv("/usr/local/bin/flightdeck", 30*time.Second, []string{"owner/repo"}),
		BuildTestsResumeArgv("/usr/local/bin/flightdeck", "/repo", "pytest", 3*time.Second, 3*time.Minute),
	}

	boolFlags := map[string]bool{
		"--since-now": true,
		"--blinkt":    true,
	}

	for _, argv := range argvs {
		for _, tok := range argv[2:] {
			if !strings.HasPrefix(tok, "--") {
				continue
			}
			flagName, _, _ := strings.Cut(tok, "=")
			var needle string
			if boolFlags[flagName] {
				needle = `["` + flagName + `"] = { "keep", values = "optional" }`
			} else {
				needle = `["` + flagName + `"] = { "keep", values = 1 }`
			}
			if !strings.Contains(rexosc.FlightDeckResumeTrustLua, needle) {
				t.Fatalf("FlightDeckResumeTrustLua missing %s", needle)
			}
		}
	}

	for _, required := range []string{
		`rex.set("resume.trust.flightdeck"`,
		`command = { "flightdeck", { "dash", "prs", "tests" } }`,
		`["--once"] = "refuse"`,
	} {
		if !strings.Contains(rexosc.FlightDeckResumeTrustLua, required) {
			t.Fatalf("FlightDeckResumeTrustLua missing %s", required)
		}
	}
}
