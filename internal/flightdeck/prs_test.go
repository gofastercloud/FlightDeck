package flightdeck

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRenderPRBoardWithWidth_Width80(t *testing.T) {
	now := time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)
	results := []RepoPRs{
		{
			Repo: "gofastercloud/FlightDeck-VeryLongRepositoryName-ForTestingWidthConstraints",
			PRs: []PRItem{
				{
					Number:      123,
					Title:       "Implement comprehensive width-aware rendering across fleet dash and PR board",
					URL:         "https://github.com/gofastercloud/FlightDeck/pull/123",
					HeadRefName: "fix/v0.3.0-dash-fleet-prs-tests-very-long-branch-name",
					State:       "MERGED",
					MergedAt:    now.Add(-2 * time.Minute),
					Comments:    []PRTextEntry{{Body: "Approved by CTO"}},
				},
				{
					Number:      124,
					Title:       "Another long merged pull request approved by owner directly on GitHub",
					URL:         "https://github.com/gofastercloud/FlightDeck/pull/124",
					HeadRefName: "feat/super-long-owner-merged-branch-name",
					State:       "MERGED",
					MergedAt:    now.Add(-4 * time.Minute),
				},
				{
					Number:         125,
					Title:          "Open pull request with changes requested and a very long title that must truncate cleanly",
					URL:            "https://github.com/gofastercloud/FlightDeck/pull/125",
					HeadRefName:    "feat/open-pr-long-branch-name",
					State:          "OPEN",
					ReviewDecision: "CHANGES_REQUESTED",
					UpdatedAt:      now.Add(-15 * time.Minute),
				},
			},
		},
	}

	out := RenderPRBoardWithWidth(results, now, 80)
	for i, rawLine := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		plain := stripTerminalEscapesForTest(rawLine)
		if w := utf8.RuneCountInString(plain); w > 80 {
			t.Errorf("line %d exceeds width 80 (got %d): %q", i+1, w, plain)
		}
	}
	if !strings.Contains(out, "(Approved by CTO)") {
		t.Errorf("expected (Approved by CTO) in output:\n%s", out)
	}
	if !strings.Contains(out, "(Approved by Owner)") {
		t.Errorf("expected (Approved by Owner) in output:\n%s", out)
	}

	// RenderPRBoard wrapper and narrow widths must work without panicking.
	_ = RenderPRBoard(results, now)
	_ = RenderPRBoardWithWidth(results, now, 45)
}

func TestRunPRBoard_UsesColumnsEnv(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	now := time.Now().UTC()
	var buf bytes.Buffer
	RunPRBoard(
		[]string{"gofastercloud/FlightDeck"},
		nil,
		time.Second,
		true,
		&buf,
		func(repo string) ([]PRItem, error) {
			return []PRItem{
				{
					Number:      42,
					Title:       "Very long PR title that would wrap if terminal width were not respected",
					URL:         "https://github.com/gofastercloud/FlightDeck/pull/42",
					HeadRefName: "fix/very-long-branch-name-that-would-wrap",
					State:       "MERGED",
					MergedAt:    now.Add(-1 * time.Minute),
					Comments:    []PRTextEntry{{Body: "Approved by CTO"}},
				},
			}, nil
		},
	)
	for i, rawLine := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		plain := stripTerminalEscapesForTest(rawLine)
		if w := utf8.RuneCountInString(plain); w > 80 {
			t.Errorf("RunPRBoard line %d exceeds width 80 (got %d): %q", i+1, w, plain)
		}
	}
}
