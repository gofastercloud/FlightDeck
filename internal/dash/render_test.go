package dash

import (
	"strings"
	"testing"
	"time"
)

func TestRenderStateBadge_WatchdogStates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state AgentState
		want  string
	}{
		{StateSuspect, "SUSPECT"},
		{StateStalled, "STALLED"},
		{StateBackoff, "BACKOFF"},
		{StateBlocked, "BLOCKED"},
	}
	for _, tc := range cases {
		got := renderStateBadge(tc.state)
		if !strings.Contains(got, tc.want) {
			t.Errorf("renderStateBadge(%q) = %q, want substring %q", tc.state, got, tc.want)
		}
	}
}

func TestRender_CriticAndMergeQueueStrip(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt: now,
		Agents: []AgentSummary{
			{ID: "b1", Name: "b1", Role: "worker", State: StateSuspect, LastActivity: now},
		},
		CriticStats: &CriticStats{
			Total:        3,
			Passed:       2,
			Failed:       1,
			LatestTaskID: "task-3",
			LatestResult: "PASS",
		},
		MergeQueue: &MergeQueueSummary{
			BaseBranch: "main",
			Total:      2,
			Queued:     1,
			Verifying:  1,
			Items: []MergeQueueItem{
				{PRNumber: 41, State: "BATCH_VERIFY"},
				{PRNumber: 42, State: "QUEUED"},
			},
		},
	}

	for _, width := range []int{120, 86} {
		out := Render(snap, RenderOptions{Session: "BS-Test", Width: width})
		if !strings.Contains(out, "Critic:") || !strings.Contains(out, "2 pass") || !strings.Contains(out, "1 fail") {
			t.Fatalf("width=%d missing Critic indicator in:\n%s", width, out)
		}
		if !strings.Contains(out, "MERGE QUEUE") || !strings.Contains(out, "#41(batch_verify)") || !strings.Contains(out, "#42(queued)") {
			t.Fatalf("width=%d missing MERGE QUEUE strip in:\n%s", width, out)
		}
		if !strings.Contains(out, "SUSPECT") {
			t.Fatalf("width=%d missing SUSPECT badge in:\n%s", width, out)
		}
	}
}

func TestResolveContextThresholds(t *testing.T) {
	t.Parallel()
	w, c := resolveContextThresholds(RenderOptions{})
	if w != 150_000 || c != 200_000 {
		t.Fatalf("default thresholds = (%d, %d), want (150000, 200000)", w, c)
	}
	w2, c2 := resolveContextThresholds(RenderOptions{ContextWarnTokens: 100_000, ContextCritTokens: 180_000})
	if w2 != 100_000 || c2 != 180_000 {
		t.Fatalf("custom thresholds = (%d, %d), want (100000, 180000)", w2, c2)
	}
}

func TestRender_WorktreeAndBranchCounts(t *testing.T) {
	t.Parallel()
	snap := Snapshot{
		GeneratedAt:      time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		WorktreeCount:    4,
		LocalBranchCount: 7,
	}
	for _, width := range []int{120, 86, 65} {
		out := Render(snap, RenderOptions{
			Session:          "BS-Test",
			Width:            width,
			WorktreeCount:    4,
			LocalBranchCount: 7,
		})
		if !strings.Contains(out, "wt:4 br:7") {
			t.Fatalf("width=%d missing wt:4 br:7 in:\n%s", width, out)
		}
	}
}

func TestRender_StalledAlertAndBadge(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt:    now,
		StalledWorkers: 1,
		TotalWorkers:   2,
		ActiveWorkers:  1,
		Agents: []AgentSummary{
			{ID: "b1", Name: "worker-stalled", Role: "worker", State: StateStalled, LastActivity: now.Add(-6 * time.Minute)},
			{ID: "b2", Name: "worker-ok", Role: "worker", State: StateWorking, LastActivity: now},
		},
	}
	for _, width := range []int{120, 86, 65} {
		out := Render(snap, RenderOptions{Session: "BS-Stall", Width: width})
		if !strings.Contains(out, "[STALLED:1]") {
			t.Fatalf("width=%d missing header [STALLED:1] badge in:\n%s", width, out)
		}
		if !strings.Contains(out, "stalled") {
			t.Fatalf("width=%d missing stalled count in:\n%s", width, out)
		}
		if width >= 76 && !strings.Contains(out, "! STALLED") {
			t.Fatalf("width=%d missing worker ! STALLED badge in:\n%s", width, out)
		}
	}
}

func TestRender_RoleBadgesAndColors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt:   now,
		TotalWorkers:  5,
		ActiveWorkers: 5,
		Agents: []AgentSummary{
			{ID: "cos", Name: "Chief of Staff", Role: "chief", State: StateWorking, LastActivity: now},
			{ID: "cto", Name: "cto-3", Role: "worker", State: StateWorking, LastActivity: now},
			{ID: "sme", Name: "builder-acorn-devops", Role: "worker", State: StateWorking, LastActivity: now},
			{ID: "critic", Name: "critic-244", Role: "worker", State: StateWorking, LastActivity: now},
			{ID: "bldr", Name: "builder-244", Role: "worker", State: StateWorking, LastActivity: now},
		},
	}

	for _, width := range []int{140, 90} {
		out := Render(snap, RenderOptions{Session: "BS-bordersquirrel", Width: width})
		plain := stripANSI(out)
		for _, want := range []string{"[CoS]", "[CTO]", "[SME:devops]", "[CRITIC]", "[BLDR]"} {
			if !strings.Contains(plain, want) {
				t.Errorf("width=%d missing badge %q in plain output:\n%s", width, want, plain)
			}
		}
		if !strings.Contains(out, "\033[1m") {
			t.Errorf("width=%d expected bold ANSI styling for leadership/specialists", width)
		}
	}

	// PM session should classify chief as [PM].
	pmSnap := Snapshot{
		GeneratedAt: now,
		Agents: []AgentSummary{
			{ID: "pm", Name: "Chief of Staff", Role: "chief", State: StateWaiting, LastActivity: now},
		},
	}
	pmOut := stripANSI(Render(pmSnap, RenderOptions{Session: "BS-PM-bordersquirrel", Width: 100}))
	if !strings.Contains(pmOut, "[PM]") {
		t.Errorf("expected [PM] badge for BS-PM session, got:\n%s", pmOut)
	}
}

func TestRender_PerAgentSparklinesCtxAndCachePolish(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	snap := Snapshot{
		GeneratedAt:     now,
		TotalWorkers:    2,
		ActiveWorkers:   2,
		TotalToolCalls:  30,
		TotalInput:      10_000,
		TotalCacheRead:  90_000,
		TotalOutput:     2_000,
		ActivityBuckets: []int{0, 1, 2, 4, 8, 2, 1, 0, 3, 5, 0, 1, 2, 4, 8, 2, 1, 0, 3, 5},
		Agents: []AgentSummary{
			{
				ID:                "b1",
				Name:              "builder-245",
				Role:              "worker",
				State:             StateWorking,
				Model:             "gemini-4-hydrogen-medium",
				ToolCalls:         18,
				InputTokens:       50_000,
				LastContextTokens: 80_000,
				LastAction:        "edit_file: render.go",
				LastActivity:      now.Add(-5 * time.Second),
				ActivityBuckets:   []int{0, 0, 1, 2, 4, 8, 3, 1, 2, 6},
			},
		},
	}

	// Wide (>=116) shows ACT sparkline and CTX%, and never duplicates cache %.
	wideOut := stripANSI(Render(snap, RenderOptions{Session: "BS-bordersquirrel", Width: 130}))
	if !strings.Contains(wideOut, "CTX%") || !strings.Contains(wideOut, "40%") {
		t.Errorf("expected CTX%% column with 40%% in wide output:\n%s", wideOut)
	}
	if !strings.Contains(wideOut, "ACT") || !strings.Contains(wideOut, "··▁▂▄█▃▁▂▆") {
		t.Errorf("expected per-agent sparkline in ACT column:\n%s", wideOut)
	}
	if strings.Contains(wideOut, "% cache)") {
		t.Errorf("should not duplicate cache percentage on Tools/Tokens line:\n%s", wideOut)
	}
	if !strings.Contains(wideOut, "Cache:") || !strings.Contains(wideOut, "90%") {
		t.Errorf("expected Cache: bar with 90%%:\n%s", wideOut)
	}

	// Medium (86) gracefully hides ACT/CTX% without clipping or broken borders.
	medOut := stripANSI(Render(snap, RenderOptions{Session: "BS-bordersquirrel", Width: 86}))
	if strings.Contains(medOut, "ACT ") {
		t.Errorf("expected ACT column hidden at width 86:\n%s", medOut)
	}
	if strings.Contains(medOut, "% cache)") {
		t.Errorf("medium width should not duplicate cache percentage:\n%s", medOut)
	}
}

func TestRenderMediumWidth76_QuotaClipped(t *testing.T) {
	t.Parallel()
	now := time.Now()
	reset := now.Add(4*time.Hour + 15*time.Minute)
	snap := Snapshot{
		GeneratedAt:   now,
		SwarmTitle:    "Quota Clip Check",
		ActiveWorkers: 1,
		TotalWorkers:  1,
		Agents: []AgentSummary{
			{
				ID:           "c1",
				Name:         "Chief of Staff",
				Role:         "chief",
				Acorn:        "security",
				State:        StateWorking,
				Model:        "gemini-4-neon-high",
				LastActivity: now.Add(-5 * time.Second),
			},
			{
				ID:           "q1",
				Name:         "qa-acorns",
				Role:         "worker",
				State:        StateWorking,
				Model:        "gemini-4-hydrogen-medium",
				LastActivity: now.Add(-3 * time.Second),
			},
		},
		Quota: &QuotaSnapshot{
			Stale: true,
			Groups: []QuotaGroup{
				{
					Name: "Gemini 3 Pro & Ultra Models",
					Buckets: []QuotaBucket{
						{
							Window:          Window5h,
							UsedPct:         85,
							BurnRatePerHour: 12.5,
							WillExhaust:     true,
							TimeToEmpty:     20 * time.Minute,
							ResetTime:       reset,
							TimeUntilReset:  4*time.Hour + 15*time.Minute,
						},
					},
				},
			},
		},
	}

	out := Render(snap, RenderOptions{Session: "BS-security", Width: 76})
	plain := stripANSI(out)
	for i, line := range strings.Split(strings.TrimSuffix(plain, "\n"), "\n") {
		if w := len([]rune(line)); w > 76 {
			t.Errorf("line %d exceeds width 76 (%d runes): %q", i+1, w, line)
		}
	}
	if !strings.Contains(plain, "[SME:") {
		t.Errorf("expected [SME:...] badge in output:\n%s", plain)
	}
	if !strings.Contains(plain, "[CRITIC]") {
		t.Errorf("expected [CRITIC] badge for qa-acorns in output:\n%s", plain)
	}

	// Verify full [SME:devops] badge fits at width 84+ (ROLE column 12).
	wideSnap := snap
	wideSnap.Agents[0].Acorn = "devops"
	widePlain := stripANSI(Render(wideSnap, RenderOptions{Session: "BS-devops", Width: 86}))
	if !strings.Contains(widePlain, "[SME:devops]") {
		t.Errorf("expected full [SME:devops] badge at width 86:\n%s", widePlain)
	}

	// Also verify quota error line is clipped at width 76.
	errSnap := snap
	errSnap.Quota = &QuotaSnapshot{
		Err: strings.Repeat("quota-backend-unreachable-", 6),
	}
	errPlain := stripANSI(Render(errSnap, RenderOptions{Session: "BS-security", Width: 76}))
	for i, line := range strings.Split(strings.TrimSuffix(errPlain, "\n"), "\n") {
		if w := len([]rune(line)); w > 76 {
			t.Errorf("error quota line %d exceeds width 76 (%d runes): %q", i+1, w, line)
		}
	}
}
