package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/flightdeck"
)

func TestRunStatsCmdHelpAndValidation(t *testing.T) {
	var out, errBuf bytes.Buffer

	if code := runStatsCmd([]string{"--help"}, &out, &errBuf, nil); code != 0 {
		t.Fatalf("--help exit = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "Usage: bsq stats") {
		t.Fatalf("expected usage in stderr, got %q", errBuf.String())
	}

	cases := [][]string{
		{"--unknown-flag"},
		{"extra-arg"},
		{"--scope", "invalid"},
		{"--since", "0d"},
		{"--since", "not-a-duration"},
	}
	for _, args := range cases {
		out.Reset()
		errBuf.Reset()
		if code := runStatsCmd(args, &out, &errBuf, nil); code != 2 {
			t.Fatalf("args %v exit = %d, want 2 (stderr=%s)", args, code, errBuf.String())
		}
	}
}

func TestRunStatsCmdJSONAndText(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var gotOpts flightdeck.StatsOptions
	stub := func(_ context.Context, opts flightdeck.StatsOptions, _ *flightdeck.StatsDeps) (flightdeck.StatsReport, error) {
		gotOpts = opts
		return flightdeck.StatsReport{
			SchemaVersion: flightdeck.StatsSchemaVersion,
			Scope:         opts.Scope,
			Window:        opts.Since,
			Project:       opts.Project,
			Repos:         []string{"gofastercloud/bordersquirrel"},
			GeneratedAt:   now,
			Totals: flightdeck.StatsMetrics{
				Delivery: flightdeck.StatsDelivery{PRsOpened: 2, PRsMerged: 1, Additions: 100, Deletions: 20, NetLoC: 80, GrossLoC: 120},
			},
			Rollups: []flightdeck.StatsRollupRow{
				{Key: "gofastercloud/bordersquirrel", Label: "gofastercloud/bordersquirrel", Metrics: flightdeck.StatsMetrics{
					Delivery: flightdeck.StatsDelivery{PRsOpened: 2, PRsMerged: 1, NetLoC: 80},
				}},
			},
		}, nil
	}

	var out, errBuf bytes.Buffer
	code := runStatsCmd([]string{
		"--scope", "project",
		"--project", "demo",
		"--repo", "gofastercloud/bordersquirrel",
		"--workdir", "/tmp/demo",
		"--since", "30d",
		"--json",
	}, &out, &errBuf, stub)
	if code != 0 {
		t.Fatalf("--json exit = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	if gotOpts.Scope != flightdeck.StatsScopeProject || gotOpts.Project != "demo" || gotOpts.Repo != "gofastercloud/bordersquirrel" || gotOpts.Workdir != "/tmp/demo" || gotOpts.Since != "30d" || !gotOpts.JSON {
		t.Fatalf("unexpected forwarded opts: %+v", gotOpts)
	}

	var decoded flightdeck.StatsReport
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
	}
	if decoded.SchemaVersion != 1 || decoded.Totals.Delivery.PRsMerged != 1 || len(decoded.Rollups) != 1 {
		t.Fatalf("unexpected decoded report: %+v", decoded)
	}

	// Text mode
	out.Reset()
	errBuf.Reset()
	code = runStatsCmd([]string{"--scope", "repo", "--since", "7d"}, &out, &errBuf, stub)
	if code != 0 {
		t.Fatalf("text mode exit = %d, want 0 (stderr=%s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "bsq stats") || !strings.Contains(out.String(), "Delivery:") {
		t.Fatalf("unexpected text output:\n%s", out.String())
	}

	// Collector error returns 1
	out.Reset()
	errBuf.Reset()
	errStub := func(context.Context, flightdeck.StatsOptions, *flightdeck.StatsDeps) (flightdeck.StatsReport, error) {
		return flightdeck.StatsReport{}, errors.New("boom")
	}
	if code := runStatsCmd([]string{"--scope", "repo"}, &out, &errBuf, errStub); code != 1 {
		t.Fatalf("collector error exit = %d, want 1", code)
	}
}
