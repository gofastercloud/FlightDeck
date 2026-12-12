package web

import (
	"context"
	"testing"
	"time"
)

type testRexSource struct {
	items   []RexBlockedItem
	capture string
}

func (s *testRexSource) ListBlocked(context.Context) ([]RexBlockedItem, error) {
	return s.items, nil
}

func (s *testRexSource) CaptureBlock(context.Context, string, string, string, int) (string, error) {
	return s.capture, nil
}

func (s *testRexSource) CurrentHeadSHA(context.Context, string, string) (string, error) {
	return "deadbeef", nil
}

func TestApprovalEngine_ExcludesNonAgentRexOSCAndTestAlerts(t *testing.T) {
	src := &testRexSource{
		items: []RexBlockedItem{
			// Smoking gun from issue #340
			{
				Host:     "local",
				Session:  "BS-app",
				BlockID:  "blk-tests",
				Kind:     "permission",
				App:      "flightdeck-tests",
				StateSeq: "seq-1",
				Title:    "at=2026-12-12T05:46:07Z",
				Summary:  "TIMEOUT (3m0s)",
			},
			// Excluded apps
			{Host: "local", Session: "BS-app", BlockID: "blk-2", Kind: "permission", App: "bsq-tests", StateSeq: "s2", Title: "Tests", Summary: "FAIL pkg/a"},
			{Host: "local", Session: "BS-app", BlockID: "blk-3", Kind: "permission", App: "dash", StateSeq: "s3", Title: "Dash", Summary: "blocked"},
			{Host: "local", Session: "BS-app", BlockID: "blk-4", Kind: "permission", App: "prs", StateSeq: "s4", Title: "PRs", Summary: "blocked"},
			{Host: "local", Session: "BS-app", BlockID: "blk-5", Kind: "permission", App: "issues", StateSeq: "s5", Title: "Issues", Summary: "blocked"},
			{Host: "local", Session: "BS-app", BlockID: "blk-6", Kind: "permission", App: "fleet", StateSeq: "s6", Title: "Fleet", Summary: "blocked"},
			// Excluded block labels (case-insensitive)
			{Host: "local", Session: "BS-app", BlockID: "blk-7", BlockLabel: "Tests", Kind: "permission", App: "agy", StateSeq: "s7", Title: "Tests", Summary: "blocked"},
			{Host: "local", Session: "BS-app", BlockID: "blk-8", BlockLabel: "agents", Kind: "permission", App: "agy", StateSeq: "s8", Title: "Agents", Summary: "blocked"},
			{Host: "local", Session: "BS-app", BlockID: "blk-9", BlockLabel: "DASH", Kind: "permission", App: "agy", StateSeq: "s9", Title: "Dash", Summary: "blocked"},
			// Test FAIL alert even without app set
			{Host: "local", Session: "BS-app", BlockID: "blk-10", BlockLabel: "worker-1", Kind: "permission", App: "agy", StateSeq: "s10", Title: "at=2026-12-12T05:46:07Z", Summary: "--- FAIL: TestFoo (0.01s)"},
			// Valid interactive agent prompt (MUST be included)
			{
				Host:       "local",
				Session:    "BS-app",
				BlockID:    "blk-orch",
				BlockLabel: "orchestrator",
				Kind:       "permission",
				App:        "agy",
				StateSeq:   "seq-valid",
				Title:      "PreToolUse run_command",
				Summary:    "git push origin feat/xyz requires approval",
			},
		},
		capture: "Allow git push origin feat/xyz?\n1. Yes\n2. No",
	}

	eng := NewApprovalEngine(ApprovalEngineConfig{
		Now: func() time.Time { return time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC) },
	}, src, nil, nil, nil, nil)

	if err := eng.Poll(context.Background()); err != nil {
		t.Fatalf("Poll: %v", err)
	}
	list := eng.List()
	if len(list) != 1 {
		t.Fatalf("got %d approvals, want exactly 1 (valid interactive prompt): %+v", len(list), list)
	}
	ap := list[0]
	if ap.BlockID != "blk-orch" {
		t.Fatalf("got BlockID=%q, want blk-orch", ap.BlockID)
	}
	if ap.Action != "Run git push on branch feat/xyz" {
		t.Fatalf("Action = %q, want intent-first summary", ap.Action)
	}
	if ap.RiskClass != RiskHigh {
		t.Fatalf("RiskClass = %q, want %q", ap.RiskClass, RiskHigh)
	}
}
