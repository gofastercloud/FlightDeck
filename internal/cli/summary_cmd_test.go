package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

func TestRunSummaryCmd_LimitParsingAndFlags(t *testing.T) {
	var gotOpts flightdeck.SummaryOptions
	stub := func(_ context.Context, opts flightdeck.SummaryOptions, _ flightdeck.SummaryDeps) (flightdeck.SummaryReport, error) {
		gotOpts = opts
		return flightdeck.SummaryReport{
			Mode:        "single-repo",
			Repos:       []string{"gofastercloud/bordersquirrel"},
			Limit:       opts.Limit,
			GeneratedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
			Shipped: []flightdeck.SummaryShippedItem{
				{Kind: "pr", Repo: "gofastercloud/bordersquirrel", Number: 145, Title: "Cut over URLs", Timestamp: time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC)},
			},
			InFlight: flightdeck.SummaryInFlight{
				Issues:   []flightdeck.SummaryInFlightIssue{},
				PRs:      []flightdeck.SummaryInFlightPR{},
				Sessions: []flightdeck.SummarySession{},
			},
			UpNext: []flightdeck.SummaryUpNextItem{
				{Repo: "gofastercloud/bordersquirrel", Number: 148, Title: "bsq summary", Priority: "P0", Ready: true},
			},
		}, nil
	}

	t.Run("default limit 3", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runSummaryCmd(nil, &stdout, &stderr, stub)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, stderr.String())
		}
		if gotOpts.Limit != 3 {
			t.Fatalf("limit = %d, want 3", gotOpts.Limit)
		}
		if !strings.Contains(stdout.String(), "Shipped (last 3)") {
			t.Fatalf("unexpected stdout: %s", stdout.String())
		}
	})

	t.Run("positional N", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runSummaryCmd([]string{"5"}, &stdout, &stderr, stub)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, stderr.String())
		}
		if gotOpts.Limit != 5 {
			t.Fatalf("limit = %d, want 5", gotOpts.Limit)
		}
	})

	t.Run("flag -n N and project/repo/workdir", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runSummaryCmd([]string{"-n", "7", "--project", "alpha", "--repo", "org/r", "--workdir", "/tmp/w"}, &stdout, &stderr, stub)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, stderr.String())
		}
		if gotOpts.Limit != 7 || gotOpts.Project != "alpha" || gotOpts.Repo != "org/r" || gotOpts.Workdir != "/tmp/w" {
			t.Fatalf("unexpected opts: %+v", gotOpts)
		}
	})

	t.Run("json output schema", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runSummaryCmd([]string{"--json", "2"}, &stdout, &stderr, stub)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, stderr.String())
		}
		var decoded flightdeck.SummaryReport
		if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
			t.Fatalf("unmarshal json: %v\n%s", err, stdout.String())
		}
		if decoded.Mode != "single-repo" || decoded.Limit != 2 || len(decoded.Shipped) != 1 || len(decoded.UpNext) != 1 {
			t.Fatalf("unexpected decoded report: %+v", decoded)
		}
	})

	t.Run("conflicting positional and -n", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runSummaryCmd([]string{"-n", "4", "5"}, &stdout, &stderr, stub)
		if code != 2 {
			t.Fatalf("exit=%d, want 2", code)
		}
		if !strings.Contains(stderr.String(), "cannot specify both positional N and -n") {
			t.Fatalf("unexpected stderr: %s", stderr.String())
		}
	})

	t.Run("non-positive limit", func(t *testing.T) {
		for _, args := range [][]string{{"0"}, {"-n", "0"}, {"-n", "-2"}} {
			var stdout, stderr bytes.Buffer
			code := runSummaryCmd(args, &stdout, &stderr, stub)
			if code != 2 {
				t.Fatalf("args=%v exit=%d, want 2", args, code)
			}
			if !strings.Contains(stderr.String(), "limit must be >= 1") {
				t.Fatalf("args=%v stderr=%s", args, stderr.String())
			}
		}
	})

	t.Run("invalid positional arg", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runSummaryCmd([]string{"abc"}, &stdout, &stderr, stub)
		if code != 2 {
			t.Fatalf("exit=%d, want 2", code)
		}
	})

	t.Run("extra positional args", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runSummaryCmd([]string{"3", "4"}, &stdout, &stderr, stub)
		if code != 2 {
			t.Fatalf("exit=%d, want 2", code)
		}
	})

	t.Run("help exits 0", func(t *testing.T) {
		for _, flagName := range []string{"-h", "--help"} {
			var stdout, stderr bytes.Buffer
			code := runSummaryCmd([]string{flagName}, &stdout, &stderr, stub)
			if code != 0 {
				t.Fatalf("%s exit=%d, want 0", flagName, code)
			}
			if !strings.Contains(stderr.String(), "Usage: bsq summary") {
				t.Fatalf("%s stderr=%s", flagName, stderr.String())
			}
		}
	})
}

func TestUsage_ListsSummaryAndBorderSquirrel(t *testing.T) {
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stderr = w
	usage()
	_ = w.Close()
	os.Stderr = origStderr

	out, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	text := string(out)
	if !strings.Contains(text, "summary") {
		t.Errorf("usage() missing summary subcommand:\n%s", text)
	}
	if !strings.Contains(text, "BorderSquirrel") {
		t.Errorf("usage() missing BorderSquirrel naming:\n%s", text)
	}
	if !strings.Contains(text, "compatibility symlink: flightdeck") {
		t.Errorf("usage() missing compatibility symlink note:\n%s", text)
	}
}
