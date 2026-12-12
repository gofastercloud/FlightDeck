package session

import (
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"slices"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
)

func TestBuildDashResumeArgv(t *testing.T) {
	t.Parallel()
	argv := bsq.BuildDashResumeArgv(
		"/usr/local/bin/bsq",
		"FD-App",
		bsq.BackendClaude,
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

	want := []string{"bsq", "dash"}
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
	t.Parallel()
	argv := bsq.BuildPRsResumeArgv("/usr/local/bin/bsq", 30*time.Second, []string{"owner/a", "owner/b"})
	want := []string{"bsq", "prs"}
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
	t.Parallel()
	argv := bsq.BuildIssuesResumeArgv("/usr/local/bin/bsq", 30*time.Second, "alpha", []string{"owner/a"}, false)
	want := []string{"bsq", "issues"}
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
	t.Parallel()
	argv := bsq.BuildTestsResumeArgv("/usr/local/bin/bsq", "/repo/app", "go test ./...", 3*time.Second, 3*time.Minute)
	want := []string{"bsq", "tests"}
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
