package flightdeck

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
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

	want := []string{"flightdeck", "dash"}
	if !slices.Equal(argv, want) {
		t.Fatalf("got %v, want %v", argv, want)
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
	want := []string{"flightdeck", "prs"}
	if !slices.Equal(argv, want) {
		t.Fatalf("got %v, want %v", argv, want)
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

func TestBuildIssuesResumeArgv(t *testing.T) {
	argv := BuildIssuesResumeArgv("/usr/local/bin/flightdeck", 30*time.Second, "alpha", []string{"owner/a"}, false)
	want := []string{"flightdeck", "issues"}
	if !slices.Equal(argv, want) {
		t.Fatalf("got %v, want %v", argv, want)
	}

	if _, err := rexosc.FormatResume(rexosc.ResumeRecord{
		PID:  42,
		Time: time.Unix(1795543200, 0),
		Argv: argv,
		Cwd:  "/repo/app",
	}, "test-token"); err != nil {
		t.Fatalf("FormatResume rejected issues argv: %v", err)
	}
}

func TestBuildTestsResumeArgv(t *testing.T) {
	argv := BuildTestsResumeArgv("/usr/local/bin/flightdeck", "/repo/app", "go test ./...", 3*time.Second, 3*time.Minute)
	want := []string{"flightdeck", "tests"}
	if !slices.Equal(argv, want) {
		t.Fatalf("got %v, want %v", argv, want)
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

func TestFlightDeckResumeTrustLua_CoversAllFlags(t *testing.T) {
	expectedFlags := []string{
		`["--session"] = { "keep", values = 1 }`,
		`["--backend"] = { "keep", values = 1 }`,
		`["--brain"] = { "keep", values = 1 }`,
		`["--claude-dir"] = { "keep", values = 1 }`,
		`["--workdir"] = { "keep", values = 1 }`,
		`["--lookback"] = { "keep", values = 1 }`,
		`["--since-now"] = { "keep", values = "optional" }`,
		`["--interval"] = { "keep", values = 1 }`,
		`["--blinkt"] = { "keep", values = "optional" }`,
		`["--blinkt-addr"] = { "keep", values = 1 }`,
		`["--quota-interval"] = { "keep", values = 1 }`,
		`["--yolo"] = { "keep", values = "optional" }`,
		`["--repo"] = { "keep", values = 1 }`,
		`["--all-repos"] = { "keep", values = "optional" }`,
		`["--limit"] = { "keep", values = 1 }`,
		`["--cmd"] = { "keep", values = 1 }`,
		`["--poll"] = { "keep", values = 1 }`,
		`["--timeout"] = { "keep", values = 1 }`,
		`["--once"] = "refuse"`,
	}

	for _, needle := range expectedFlags {
		if !strings.Contains(rexosc.FlightDeckResumeTrustLua, needle) {
			t.Fatalf("FlightDeckResumeTrustLua missing %s", needle)
		}
	}

	for _, required := range []string{
		`rex.set("resume.trust.flightdeck"`,
		`command = { "flightdeck", { "dash", "issues", "prs", "tests" } }`,
	} {
		if !strings.Contains(rexosc.FlightDeckResumeTrustLua, required) {
			t.Fatalf("FlightDeckResumeTrustLua missing %s", required)
		}
	}
}
