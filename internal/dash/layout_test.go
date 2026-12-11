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
			{Time: now.Add(-25 * time.Second), Agent: "layout-split", Summary: "read_file: cmd/bsq/main.go"},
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
		out := Render(snap, RenderOptions{Session: "BS-App", Width: w, BlinktActive: true})
		assertAllLinesWithinWidth(t, out, w)

		plain := stripANSI(out)
		if !strings.Contains(plain, " │ ") {
			t.Fatalf("width %d: expected vertical split ' │ ', got:\n%s", w, plain)
		}

		// Top 3-column strip: Header | Agent Summary | Quota
		// Middle full-width hero band: Agent Roster (no │)
		// Bottom 2-column strip: Recent Events | Swarm Board
		var topSawHeader, topSawSummary, topSawQuota bool
		var rosterSawHeader, rosterSawWorker bool
		var botSawEvents, botSawBoard bool

		for _, line := range strings.Split(strings.TrimSuffix(plain, "\n"), "\n") {
			parts := strings.Split(line, "│")
			switch len(parts) {
			case 3:
				if strings.Contains(parts[0], "AGENTS") {
					topSawHeader = true
				}
				if strings.Contains(parts[1], "Workers:") {
					topSawSummary = true
				}
				if strings.Contains(parts[2], "Quota (Gemini)") {
					topSawQuota = true
				}
			case 1:
				if strings.Contains(line, "AGENT") && strings.Contains(line, "STATE") && strings.Contains(line, "CTX%") {
					rosterSawHeader = true
				}
				if strings.Contains(line, "layout-split") && strings.Contains(line, "[BLDR]") {
					rosterSawWorker = true
				}
			case 2:
				if strings.Contains(parts[0], "RECENT EVENTS") {
					botSawEvents = true
				}
				if strings.Contains(parts[1], "SWARM BOARD (#7)") {
					botSawBoard = true
				}
			}
		}

		if !topSawHeader || !topSawSummary || !topSawQuota {
			t.Errorf("width %d: missing top 3-column strip sections (header=%v summary=%v quota=%v):\n%s",
				w, topSawHeader, topSawSummary, topSawQuota, plain)
		}
		if !rosterSawHeader || !rosterSawWorker {
			t.Errorf("width %d: missing full-width Agent Roster hero band (header=%v worker=%v):\n%s",
				w, rosterSawHeader, rosterSawWorker, plain)
		}
		if !botSawEvents || !botSawBoard {
			t.Errorf("width %d: missing bottom 2-column strip sections (events=%v board=%v):\n%s",
				w, botSawEvents, botSawBoard, plain)
		}
	}

	// Verify Height softly caps RecentEvents without dropping below 2
	outShort := Render(snap, RenderOptions{Session: "BS-App", Width: 120, Height: 10})
	assertAllLinesWithinWidth(t, outShort, 120)
	plainShort := stripANSI(outShort)
	if !strings.Contains(plainShort, "RECENT EVENTS") {
		t.Errorf("expected RECENT EVENTS to remain present even with small Height")
	}
}

func TestRender_MediumLayout(t *testing.T) {
	snap := sampleLayoutSnapshot()
	for _, w := range []int{80, 90} {
		out := Render(snap, RenderOptions{Session: "BS-App", Width: w, BlinktActive: true})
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
		out := Render(snap, RenderOptions{Session: "BS-App", Width: w, BlinktActive: false})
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

func TestKilledWorkerRowCap(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt: now,
		SwarmTitle:  "Polish Release",
		SwarmGoal:   "Cap killed workers across responsive layouts",
		Agents: []AgentSummary{
			{ID: "c1", Name: "Chief of Staff", Role: "chief", Model: "gemini-4-neon-high", State: StateWaiting, ToolCalls: 5, InputTokens: 10000, LastAction: "swarm add", LastActivity: now.Add(-1 * time.Minute)},
			{ID: "w1", Name: "dash-work", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateWorking, ToolCalls: 12, InputTokens: 32000, LastAction: "edit render.go", LastActivity: now.Add(-10 * time.Second)},
			{ID: "w2", Name: "dash-wait", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateWaiting, ToolCalls: 8, InputTokens: 21000, LastAction: "read scanner.go", LastActivity: now.Add(-20 * time.Second)},
			{ID: "w3", Name: "dash-idle", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateIdle, ToolCalls: 4, InputTokens: 15000, LastAction: "go test", LastActivity: now.Add(-30 * time.Second)},
			{ID: "w4", Name: "dash-err", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateError, ToolCalls: 3, InputTokens: 11000, LastAction: "build failed", LastActivity: now.Add(-40 * time.Second)},
			// 5 killed agents in unsorted LastActivity order.
			{ID: "k-old1", Name: "old-one", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateKilled, LastActivity: now.Add(-50 * time.Minute)},
			{ID: "k-rec2", Name: "rec-two", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateKilled, LastActivity: now.Add(-5 * time.Minute)},
			{ID: "k-old2", Name: "old-two", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateKilled, LastActivity: now.Add(-40 * time.Minute)},
			{ID: "k-rec1", Name: "rec-one", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateKilled, LastActivity: now.Add(-2 * time.Minute)},
			{ID: "k-rec3", Name: "rec-three", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateKilled, LastActivity: now.Add(-10 * time.Minute)},
		},
	}

	widths := []int{140, 120, 100, 90, 80, 76}
	for _, w := range widths {
		out := Render(snap, RenderOptions{Session: "FD", Width: w})
		assertAllLinesWithinWidth(t, out, w)
		plain := stripANSI(out)

		for _, mustHave := range []string{"Chief of St", "dash-work", "dash-wait", "dash-idle", "dash-err", "rec-one", "rec-two", "rec-three", "+2 more killed"} {
			if !strings.Contains(plain, mustHave) {
				t.Errorf("width %d: expected %q in output:\n%s", w, mustHave, plain)
			}
		}
		for _, mustOmit := range []string{"old-one", "old-two"} {
			if strings.Contains(plain, mustOmit) {
				t.Errorf("width %d: expected older killed agent %q to be omitted:\n%s", w, mustOmit, plain)
			}
		}
	}

	// Verify no "+N more killed" line when <= 3 killed agents exist.
	snapThree := snap
	snapThree.Agents = []AgentSummary{
		snap.Agents[0],
		snap.Agents[1],
		snap.Agents[5],
		snap.Agents[6],
		snap.Agents[8],
	}
	for _, w := range []int{140, 90} {
		plain := stripANSI(Render(snapThree, RenderOptions{Session: "FD", Width: w}))
		if strings.Contains(plain, "more killed") {
			t.Errorf("width %d: unexpected 'more killed' line when <= 3 killed agents exist:\n%s", w, plain)
		}
	}
}

func TestHighContextIndicator(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt: now,
		SwarmTitle:  "Context Indicator",
		Agents: []AgentSummary{
			{ID: "a1", Name: "Chief of Staff", Role: "chief", Model: "gemini-4-neon-high", State: StateWorking, InputTokens: 200_000, LastContextTokens: 150_000, LastAction: "review PR", LastActivity: now.Add(-5 * time.Second)},
			{ID: "a2", Name: "builder-crit", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateWorking, InputTokens: 350_000, LastContextTokens: 260_000, LastAction: "edit render.go", LastActivity: now.Add(-8 * time.Second)},
			{ID: "a3", Name: "builder-ok", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateWorking, InputTokens: 290_000, LastContextTokens: 149_999, LastAction: "run tests", LastActivity: now.Add(-12 * time.Second)},
			{ID: "a4", Name: "builder-dead", Role: "worker", Model: "gemini-4-hydrogen-medium", State: StateKilled, InputTokens: 400_000, LastContextTokens: 280_000, LastAction: "finished", LastActivity: now.Add(-2 * time.Minute)},
		},
	}

	for _, w := range []int{140, 100, 90, 80} {
		out := Render(snap, RenderOptions{Session: "FD", Width: w})
		assertAllLinesWithinWidth(t, out, w)
		plain := stripANSI(out)

		want150 := "[ctx 150k]"
		want260 := "[ctx 260k]"
		if !strings.Contains(plain, want150) {
			t.Errorf("width %d: expected %s for 150_000 live agent:\n%s", w, want150, plain)
		}
		if !strings.Contains(out, ansiYellow+want150) {
			t.Errorf("width %d: expected amber %s for 150_000 live agent:\n%s", w, want150, out)
		}
		if !strings.Contains(plain, want260) {
			t.Errorf("width %d: expected %s for 260_000 live agent:\n%s", w, want260, plain)
		}
		if !strings.Contains(out, ansiRed+want260) {
			t.Errorf("width %d: expected red %s for 260_000 live agent:\n%s", w, want260, out)
		}
		if strings.Contains(plain, "[ctx 149k]") {
			t.Errorf("width %d: did not expect [ctx 149k] for 149_999 agent:\n%s", w, plain)
		}
		if strings.Contains(plain, "[ctx 280k]") {
			t.Errorf("width %d: did not expect [ctx 280k] for killed agent:\n%s", w, plain)
		}
	}
}

func TestEscalationBanner_AllLayoutsAndWidth(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	longReason := "security/secrets rotation required for OAuth signing key across all production workers before merging PR #99"
	snap := Snapshot{
		GeneratedAt: now,
		SwarmTitle:  "Escalation Banner",
		BoardHead:   5,
		BoardPosts: []BoardPost{
			{Seq: 5, Time: now, Agent: "builder-1", Summary: "Routine update after escalation"},
		},
		ActiveEscalation: &EscalationAlert{
			Seq:    1,
			Time:   now.Add(-2 * time.Minute),
			Agent:  "cto-4",
			Tag:    "escalate",
			Reason: longReason,
		},
		Agents: []AgentSummary{
			{ID: "a1", Name: "Chief of Staff", Role: "chief", Model: "gemini-4-neon-high", State: StateWorking, LastAction: "waiting for approval", LastActivity: now},
		},
	}

	for _, w := range []int{120, 80, 60} {
		out := Render(snap, RenderOptions{Session: "FD", Width: w})
		assertAllLinesWithinWidth(t, out, w)
		plain := stripANSI(out)
		if !strings.Contains(plain, "▲ APPROVAL NEEDED:") {
			t.Fatalf("width %d: expected escalation banner:\n%s", w, plain)
		}
		if w >= 76 {
			bannerIdx := strings.Index(plain, "▲ APPROVAL NEEDED:")
			boardIdx := strings.Index(plain, "SWARM BOARD")
			if boardIdx < 0 || bannerIdx > boardIdx {
				t.Fatalf("width %d: expected escalation banner above SWARM BOARD (banner=%d, board=%d):\n%s", w, bannerIdx, boardIdx, plain)
			}
		}
	}

	// Also verify banner renders in wide and medium when BoardPosts is empty.
	snapNoPosts := snap
	snapNoPosts.BoardPosts = nil
	for _, w := range []int{120, 80} {
		out := Render(snapNoPosts, RenderOptions{Session: "FD", Width: w})
		assertAllLinesWithinWidth(t, out, w)
		if !strings.Contains(stripANSI(out), "▲ APPROVAL NEEDED:") {
			t.Fatalf("width %d: expected escalation banner even when BoardPosts is empty:\n%s", w, stripANSI(out))
		}
	}
}

func TestRenderYOLOHeaderBadge(t *testing.T) {
	now := time.Date(2026, 4, 15, 14, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt: now,
		SwarmTitle:  "YOLO Epic",
		Agents: []AgentSummary{
			{ID: "a1", Name: "cto", Role: "cto", Model: "gemini-4-neon-high", State: StateWorking, LastActivity: now},
		},
	}

	for _, w := range []int{120, 80, 52, 30} {
		out := Render(snap, RenderOptions{
			Session: "BS-VeryLongRepositoryName",
			Width:   w,
			YOLO:    true,
		})
		assertAllLinesWithinWidth(t, out, w)
		if !strings.Contains(stripANSI(out), "[YOLO]") {
			t.Fatalf("width %d: expected [YOLO] badge in header:\n%s", w, stripANSI(out))
		}
		if !strings.Contains(out, ansiBold+ansiRed+"[YOLO]"+ansiReset) {
			t.Fatalf("width %d: expected bold red [YOLO] ANSI sequence", w)
		}
	}

	outNoYOLO := Render(snap, RenderOptions{
		Session: "BS-Demo",
		Width:   80,
		YOLO:    false,
	})
	if strings.Contains(stripANSI(outNoYOLO), "[YOLO]") {
		t.Fatalf("did not expect [YOLO] badge when YOLO=false:\n%s", stripANSI(outNoYOLO))
	}
}
