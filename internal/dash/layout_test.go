package dash

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func sampleLayoutSnapshot() Snapshot {
	now := time.Date(2026, 12, 8, 15, 30, 0, 0, time.UTC)
	buckets := make([]int, 20)
	buckets[18] = 3
	buckets[19] = 6

	return Snapshot{
		GeneratedAt:      now,
		SwarmTitle:       "Responsive Layout",
		SwarmGoal:        "Implement 3-tier responsive dashboard layout with live terminal sizing",
		ActiveWorkers:    2,
		TotalWorkers:     3,
		TotalToolCalls:   42,
		TotalInput:       120_000,
		TotalCacheRead:   90_000,
		TotalOutput:      8_500,
		ExternalSessions: 1,
		ExternalActive:   1,
		ActivityBuckets:  buckets,
		BoardHead:        7,
		Quota: &QuotaSnapshot{
			FetchedAt: now,
			Groups: []QuotaGroup{{
				Name: "Gemini Models",
				Buckets: []QuotaBucket{
					{
						ID:              "g-5h",
						Window:          Window5h,
						UsedPct:         35,
						BurnRatePerHour: 12.5,
						ProjectedEndPct: 60,
						ResetTime:       now.Add(2 * time.Hour),
						TimeUntilReset:  2 * time.Hour,
					},
					{
						ID:                "g-wk",
						Window:            WindowWeekly,
						UsedPct:           88,
						RemainingFraction: 0.12,
						BurnRatePerHour:   0.8,
						WillExhaust:       true,
						TimeToEmpty:       10 * time.Hour,
						ResetTime:         now.Add(48 * time.Hour),
						TimeUntilReset:    48 * time.Hour,
					},
				},
			}},
		},
		Agents: []AgentSummary{
			{
				Name:         "Chief of Staff",
				Role:         "chief",
				State:        StateWaiting,
				Model:        "gemini-pro-orchestrator-neon",
				ToolCalls:    12,
				InputTokens:  50_000,
				OutputTokens: 2_000,
				LastAction:   "swarm: status",
				LastActivity: now.Add(-15 * time.Second),
			},
			{
				Name:         "layout-split",
				Role:         "worker",
				State:        StateWorking,
				Model:        "gemini-4-hydrogen-medium",
				ToolCalls:    20,
				InputTokens:  45_000,
				OutputTokens: 4_500,
				LastAction:   "edit_file: render.go",
				UnreadBoard:  1,
				LastActivity: now.Add(-5 * time.Second),
			},
			{
				Name:         "quota-worker",
				Role:         "worker",
				State:        StateKilled,
				Model:        "gemini-4-hydrogen-low",
				Task:         "Implement quota bar",
				ToolCalls:    10,
				InputTokens:  25_000,
				OutputTokens: 2_000,
				LastActivity: now.Add(-2 * time.Minute),
			},
		},
		BoardPosts: []BoardPost{
			{Seq: 7, Time: now.Add(-1 * time.Minute), Agent: "coordinator", Summary: "@layout-split implement 3-tier layout"},
			{Seq: 6, Time: now.Add(-3 * time.Minute), Agent: "quota-worker", Summary: "@coordinator [done] quota tests pass"},
			{Seq: 5, Time: now.Add(-5 * time.Minute), Agent: "coordinator", Summary: "Starting responsive layout sprint"},
			{Seq: 4, Time: now.Add(-7 * time.Minute), Agent: "quota-worker", Summary: "Earlier post should be capped at 3 in wide"},
		},
		RecentEvents: []EventEntry{
			{Time: now.Add(-5 * time.Second), Agent: "layout-split", Summary: "edit_file: internal/dash/render.go"},
			{Time: now.Add(-15 * time.Second), Agent: "Chief of Staff", Summary: "swarm: status"},
			{Time: now.Add(-25 * time.Second), Agent: "layout-split", Summary: "read_file: cmd/flightdeck/main.go"},
			{Time: now.Add(-35 * time.Second), Agent: "quota-worker", Summary: "cmd: go test ./..."},
			{Time: now.Add(-45 * time.Second), Agent: "quota-worker", Summary: "edit_file: internal/dash/quota.go"},
			{Time: now.Add(-55 * time.Second), Agent: "layout-split", Summary: "cmd: git status"},
		},
	}
}

func assertAllLinesWithinWidth(t *testing.T, out string, maxWidth int) {
	t.Helper()
	plain := stripANSI(out)
	for i, line := range strings.Split(strings.TrimSuffix(plain, "\n"), "\n") {
		if n := utf8.RuneCountInString(line); n > maxWidth {
			t.Errorf("line %d exceeds width %d (%d runes): %q", i+1, maxWidth, n, line)
		}
	}
}

func TestRender_WideLayout(t *testing.T) {
	snap := sampleLayoutSnapshot()
	for _, w := range []int{100, 120, 140} {
		out := Render(snap, RenderOptions{Session: "FD-FlightDeck", Width: w, BlinktActive: true})
		assertAllLinesWithinWidth(t, out, w)

		plain := stripANSI(out)
		if !strings.Contains(plain, " │") {
			t.Fatalf("width %d: expected vertical split ' │', got:\n%s", w, plain)
		}

		var leftSawStats, leftSawQuota, leftSawBoard bool
		var rightSawAgents, rightSawEvents bool
		for _, line := range strings.Split(strings.TrimSuffix(plain, "\n"), "\n") {
			parts := strings.SplitN(line, "│", 2)
			if len(parts) != 2 {
				continue
			}
			left, right := parts[0], parts[1]
			if strings.Contains(left, "Workers:") {
				leftSawStats = true
			}
			if strings.Contains(left, "Quota (Gemini)") {
				leftSawQuota = true
			}
			if strings.Contains(left, "SWARM BOARD (#7)") {
				leftSawBoard = true
			}
			if strings.Contains(right, "AGENT") && strings.Contains(right, "STATE") {
				rightSawAgents = true
			}
			if strings.Contains(right, "RECENT EVENTS") {
				rightSawEvents = true
			}
		}

		if !leftSawStats || !leftSawQuota || !leftSawBoard {
			t.Errorf("width %d: missing left column sections (stats=%v quota=%v board=%v):\n%s",
				w, leftSawStats, leftSawQuota, leftSawBoard, plain)
		}
		if !rightSawAgents || !rightSawEvents {
			t.Errorf("width %d: missing right column sections (agents=%v events=%v):\n%s",
				w, rightSawAgents, rightSawEvents, plain)
		}
	}

	// Verify Height softly caps RecentEvents without dropping below 2
	outShort := Render(snap, RenderOptions{Session: "FD-FlightDeck", Width: 120, Height: 10})
	assertAllLinesWithinWidth(t, outShort, 120)
	plainShort := stripANSI(outShort)
	if !strings.Contains(plainShort, "RECENT EVENTS") {
		t.Errorf("expected RECENT EVENTS to remain present even with small Height")
	}
}

func TestRender_MediumLayout(t *testing.T) {
	snap := sampleLayoutSnapshot()
	for _, w := range []int{80, 90} {
		out := Render(snap, RenderOptions{Session: "FD-FlightDeck", Width: w, BlinktActive: true})
		assertAllLinesWithinWidth(t, out, w)

		plain := stripANSI(out)
		if strings.Contains(plain, "│") {
			t.Errorf("width %d: expected stacked layout without '│', got:\n%s", w, plain)
		}
		for _, want := range []string{
			"Workers:",
			"Quota (Gemini)",
			"AGENT",
			"layout-split",
			"SWARM BOARD (#7)",
			"RECENT EVENTS",
		} {
			if !strings.Contains(plain, want) {
				t.Errorf("width %d: missing %q:\n%s", w, want, plain)
			}
		}
	}
}

func TestRender_NarrowLayout(t *testing.T) {
	snap := sampleLayoutSnapshot()
	for _, w := range []int{52, 70} {
		out := Render(snap, RenderOptions{Session: "FD-FlightDeck", Width: w, BlinktActive: false})
		assertAllLinesWithinWidth(t, out, w)

		plain := stripANSI(out)
		for _, forbidden := range []string{
			"LAST ACTION",
			"layout-split",
			"Chief of Staff",
			"SWARM BOARD",
			"RECENT EVENTS",
		} {
			if strings.Contains(plain, forbidden) {
				t.Errorf("width %d: narrow mode should omit %q:\n%s", w, forbidden, plain)
			}
		}
		for _, want := range []string{
			"Workers:",
			"Tools:",
			"Tokens:",
			"Activity:",
			"Cache:",
			"5h:",
			"Wk:",
		} {
			if !strings.Contains(plain, want) {
				t.Errorf("width %d: narrow mode missing %q:\n%s", w, want, plain)
			}
		}
	}

	// Minimum width clamping (< 30 clamps to 30)
	outMin := Render(snap, RenderOptions{Session: "FD", Width: 20})
	assertAllLinesWithinWidth(t, outMin, 30)
}

func TestANSIHelpers(t *testing.T) {
	colored := ansiRed + ansiBold + "██─●hello" + ansiReset
	if got := visibleWidth(colored); got != 9 {
		t.Fatalf("visibleWidth(%q) = %d, want 9", colored, got)
	}

	clipped := clipVisible(colored, 5)
	if got := visibleWidth(clipped); got != 5 {
		t.Fatalf("clipVisible width = %d, want 5 (%q)", got, clipped)
	}
	if !strings.HasSuffix(clipped, "…"+ansiReset) {
		t.Fatalf("expected clipped string to end with ellipsis+reset, got %q", clipped)
	}
	if stripANSI(clipped) != "██─●…" {
		t.Fatalf("stripANSI(clipped) = %q, want %q", stripANSI(clipped), "██─●…")
	}

	// Unclosed CSI sequence should still get ansiReset when not truncated
	unclosed := ansiCyan + "abc"
	if got := clipVisible(unclosed, 10); !strings.HasSuffix(got, ansiReset) {
		t.Fatalf("expected ansiReset appended to unclosed CSI string, got %q", got)
	}

	padded := padVisible(ansiGreen+"● ok"+ansiReset, 8)
	if got := visibleWidth(padded); got != 8 {
		t.Fatalf("padVisible width = %d, want 8", got)
	}
	if stripANSI(padded) != "● ok    " {
		t.Fatalf("stripANSI(padded) = %q, want %q", stripANSI(padded), "● ok    ")
	}
}
