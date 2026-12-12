package boards

import (
	"bytes"
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRenderPRBoardWithWidth_Width80(t *testing.T) {
	now := time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)
	results := []RepoPRs{
		{
			Repo: "gofastercloud/bordersquirrel-VeryLongRepositoryName-ForTestingWidthConstraints",
			PRs: []gh.PRItem{
				{
					Number:      123,
					Title:       "Implement comprehensive width-aware rendering across fleet dash and PR board",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/123",
					HeadRefName: "fix/v0.3.0-dash-fleet-prs-tests-very-long-branch-name",
					State:       "MERGED",
					MergedAt:    now.Add(-2 * time.Minute),
					Comments:    []gh.PRTextEntry{{Body: "Approved by CTO"}},
				},
				{
					Number:      124,
					Title:       "Another long merged pull request approved by owner directly on GitHub",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/124",
					HeadRefName: "feat/super-long-owner-merged-branch-name",
					State:       "MERGED",
					MergedAt:    now.Add(-4 * time.Minute),
				},
				{
					Number:         125,
					Title:          "Open pull request with changes requested and a very long title that must truncate cleanly",
					URL:            "https://github.com/gofastercloud/bordersquirrel/pull/125",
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
		[]string{"gofastercloud/bordersquirrel"},
		nil,
		time.Second,
		true,
		&buf,
		func(repo string) ([]gh.PRItem, error) {
			return []gh.PRItem{
				{
					Number:      42,
					Title:       "Very long PR title that would wrap if terminal width were not respected",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/42",
					HeadRefName: "fix/very-long-branch-name-that-would-wrap",
					State:       "MERGED",
					MergedAt:    now.Add(-1 * time.Minute),
					Comments:    []gh.PRTextEntry{{Body: "Approved by CTO"}},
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

func TestPRItemJSONBackwardsCompatAndExtendedFields(t *testing.T) {
	legacyJSON := `[{"number":10,"title":"Legacy","url":"https://example.com/10","headRefName":"feat/legacy","state":"OPEN"}]`
	var legacy []gh.PRItem
	if err := json.Unmarshal([]byte(legacyJSON), &legacy); err != nil {
		t.Fatalf("unmarshal legacy PRItem: %v", err)
	}
	if len(legacy) != 1 || legacy[0].Number != 10 || legacy[0].HeadRefOid != "" {
		t.Fatalf("unexpected legacy PRItem: %+v", legacy)
	}

	extJSON := `[{
		"number": 11,
		"title": "Extended",
		"url": "https://example.com/11",
		"headRefName": "feat/ext",
		"headRefOid": "deadbeef1234",
		"baseRefName": "main",
		"mergeStateStatus": "CLEAN",
		"statusCheckRollup": [{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}],
		"files": [{"path": "internal/bsq/prs.go", "additions": 10, "deletions": 2}],
		"state": "OPEN"
	}]`
	var ext []gh.PRItem
	if err := json.Unmarshal([]byte(extJSON), &ext); err != nil {
		t.Fatalf("unmarshal extended PRItem: %v", err)
	}
	if len(ext) != 1 || ext[0].HeadRefOid != "deadbeef1234" || ext[0].BaseRefName != "main" || ext[0].MergeStateStatus != "CLEAN" {
		t.Fatalf("unexpected extended fields: %+v", ext[0])
	}
	if len(ext[0].StatusCheckRollup) != 1 || ext[0].StatusCheckRollup[0].Conclusion != "SUCCESS" {
		t.Fatalf("unexpected statusCheckRollup: %+v", ext[0].StatusCheckRollup)
	}
	if len(ext[0].Files) != 1 || ext[0].Files[0].Path != "internal/bsq/prs.go" {
		t.Fatalf("unexpected files: %+v", ext[0].Files)
	}
}

func TestEnrichPRsWithTelemetry(t *testing.T) {
	workdir := t.TempDir()
	now := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)

	// No artefacts yet -> no-op.
	basePRs := []gh.PRItem{
		{Number: 101, Title: "Pass PR", HeadRefName: "feat/pass", HeadRefOid: "sha-pass-1", State: "OPEN"},
		{Number: 102, Title: "Stale PR", HeadRefName: "feat/stale", HeadRefOid: "sha-new-2", State: "OPEN"},
		{Number: 103, Title: "Fail PR", HeadRefName: "feat/fail", HeadRefOid: "sha-fail-3", State: "OPEN", Body: "BSQ-Task: task-fail"},
		{Number: 104, Title: "Ejected PR", HeadRefName: "feat/eject", State: "OPEN"},
		{Number: 105, Title: "Bisect PR", HeadRefName: "feat/bisect", State: "OPEN"},
		{Number: 106, Title: "Landing PR", HeadRefName: "feat/land", State: "OPEN"},
		{Number: 107, Title: "Merged PR", HeadRefName: "feat/merged", State: "MERGED"},
	}
	if got := EnrichPRsWithTelemetry(workdir, basePRs); got[0].CriticBadge != "" || got[0].MQBadge != "" {
		t.Fatalf("expected empty badges when no artefacts exist, got %+v", got[0])
	}

	store := gate.MQStore{
		SchemaVersion: gate.MQSchemaVersion,
		BaseBranch:    "main",
		UpdatedAt:     now,
		Items: []gate.MQItem{
			{PRNumber: 101, TaskID: "task-pass", Branch: "feat/pass", State: gate.MQStateQueued, UpdatedAt: now},
			{PRNumber: 102, TaskID: "task-stale", Branch: "feat/stale", State: gate.MQStateBatchVerify, UpdatedAt: now},
			{PRNumber: 104, TaskID: "task-eject", Branch: "feat/eject", State: gate.MQStateEjected, UpdatedAt: now},
			{PRNumber: 105, TaskID: "task-bisect", Branch: "feat/bisect", State: gate.MQStateBisecting, UpdatedAt: now},
			{PRNumber: 106, TaskID: "task-land", Branch: "feat/land", State: gate.MQStateLanding, UpdatedAt: now},
			{PRNumber: 107, TaskID: "task-merged", Branch: "feat/merged", State: gate.MQStateMerged, UpdatedAt: now},
		},
	}
	if err := gate.SaveMQStore(workdir, store); err != nil {
		t.Fatalf("SaveMQStore: %v", err)
	}

	verdicts := []gate.CriticVerdict{
		{
			SchemaVersion:    gate.VerdictSchemaVersion,
			TaskID:           "task-pass",
			Verdict:          gate.VerdictPass,
			Attempt:          1,
			DiffSHA:          strings.Repeat("a", 40),
			HeadSHA:          "sha-pass-1",
			CriticModel:      "gemini-4-neon-high",
			DurationMs:       1200,
			EvidenceCommands: []gate.EvidenceCommand{{Command: "go test ./...", ExitCode: 0, Summary: "ok"}},
			BlockingFindings: []gate.BlockingFinding{},
			CreatedAt:        now,
		},
		{
			SchemaVersion:    gate.VerdictSchemaVersion,
			TaskID:           "task-stale",
			Verdict:          gate.VerdictPass,
			Attempt:          1,
			DiffSHA:          strings.Repeat("b", 40),
			HeadSHA:          "sha-old-2",
			CriticModel:      "gemini-4-neon-high",
			DurationMs:       900,
			EvidenceCommands: []gate.EvidenceCommand{{Command: "go test ./...", ExitCode: 0, Summary: "ok"}},
			BlockingFindings: []gate.BlockingFinding{},
			CreatedAt:        now,
		},
		{
			SchemaVersion:    gate.VerdictSchemaVersion,
			TaskID:           "task-fail",
			Verdict:          gate.VerdictFail,
			Attempt:          2,
			DiffSHA:          strings.Repeat("c", 40),
			HeadSHA:          "sha-fail-3",
			CriticModel:      "gemini-4-neon-high",
			DurationMs:       1500,
			EvidenceCommands: []gate.EvidenceCommand{{Command: "go test ./...", ExitCode: 1, Summary: "fail"}},
			BlockingFindings: []gate.BlockingFinding{{Code: gate.FindingCheckFailed, File: "a.go", Line: 1, Message: "fail", Remediation: "fix"}},
			CreatedAt:        now,
		},
	}
	for _, v := range verdicts {
		if err := gate.WriteCriticVerdict(workdir, v); err != nil {
			t.Fatalf("WriteCriticVerdict(%s): %v", v.TaskID, err)
		}
	}

	enriched := EnrichPRsWithTelemetry(workdir, basePRs)
	want := []struct {
		critic string
		mq     string
	}{
		{"CRITIC:PASS", "MQ:QUEUED"},
		{"CRITIC:STALE", "MQ:BATCH"},
		{"CRITIC:FAIL", ""},
		{"", "MQ:EJECTED"},
		{"", "MQ:BISECT"},
		{"", "MQ:LANDING"},
		{"", "MQ:MERGED"},
	}
	for i, w := range want {
		if enriched[i].CriticBadge != w.critic {
			t.Errorf("PR #%d CriticBadge = %q, want %q", enriched[i].Number, enriched[i].CriticBadge, w.critic)
		}
		if enriched[i].MQBadge != w.mq {
			t.Errorf("PR #%d MQBadge = %q, want %q", enriched[i].Number, enriched[i].MQBadge, w.mq)
		}
	}
}

func TestRenderPRBoardWithWidth_BadgesRespectWidth(t *testing.T) {
	now := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	results := []RepoPRs{
		{
			Repo: "gofastercloud/bordersquirrel",
			PRs: []gh.PRItem{
				{
					Number:      201,
					Title:       "Implement adversarial critic & merge queue telemetry badges cleanly",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/201",
					HeadRefName: "feat/wave5-pr4b-prs-review-retro",
					State:       "OPEN",
					UpdatedAt:   now.Add(-5 * time.Minute),
					CriticBadge: "CRITIC:PASS",
					MQBadge:     "MQ:BATCH",
				},
			},
		},
	}

	wideOut := RenderPRBoardWithWidth(results, now, 120)
	if !strings.Contains(wideOut, "CRITIC:PASS") || !strings.Contains(wideOut, "MQ:BATCH") {
		t.Errorf("expected full badges at width 120:\n%s", wideOut)
	}

	for _, w := range []int{120, 80, 45} {
		out := RenderPRBoardWithWidth(results, now, w)
		for i, rawLine := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
			plain := stripTerminalEscapesForTest(rawLine)
			if rw := utf8.RuneCountInString(plain); rw > w {
				t.Errorf("width %d line %d exceeds limit (got %d): %q", w, i+1, rw, plain)
			}
		}
	}
}

func TestDefaultPRFetcher_GHAppIntegration(t *testing.T) {
	_, pkcs1, _ := generateTestRSAKeyPair(t)
	cfgDir := t.TempDir()
	pemPath := filepath.Join(cfgDir, "github-app.pem")
	if err := os.WriteFile(pemPath, pkcs1, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/88/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "ghs_prs_test",
				"expires_at": now.Add(time.Hour),
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls":
			if r.URL.Query().Get("state") == "open" {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":     5,
						"title":      "Open via App",
						"html_url":   "https://github.com/org/repo/pull/5",
						"state":      "open",
						"updated_at": now,
						"head":       map[string]string{"ref": "feat/app", "sha": "sha5"},
						"base":       map[string]string{"ref": "main"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":     4,
					"title":      "Merged via App",
					"html_url":   "https://github.com/org/repo/pull/4",
					"state":      "closed",
					"updated_at": now.Add(-time.Minute),
					"merged_at":  now.Add(-time.Minute),
					"head":       map[string]string{"ref": "feat/old", "sha": "sha4"},
					"base":       map[string]string{"ref": "main"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/4/comments":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"body": "Approved by CTO"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/4/reviews":
			_ = json.NewEncoder(w).Encode([]map[string]string{})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	envContent := "BSQ_GH_APP_ID=77\nBSQ_GH_APP_INSTALLATION_ID=88\nBSQ_GH_APP_API_BASE_URL=" + srv.URL + "\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "github-app.env"), []byte(envContent), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(bsq.EnvGHAppConfigDir, cfgDir)

	prs, err := DefaultPRFetcher("org/repo")
	if err != nil {
		t.Fatalf("DefaultPRFetcher failed: %v", err)
	}
	if len(prs) != 2 || prs[0].Number != 5 || prs[1].Number != 4 {
		t.Fatalf("unexpected PRs: %+v", prs)
	}
	if MergeApprovalLabel(prs[1]) != "Approved by CTO" {
		t.Fatalf("MergeApprovalLabel = %q, want Approved by CTO", MergeApprovalLabel(prs[1]))
	}
}

func TestRenderPRBoardWithWidth_RateLimitedWithCachedSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	resetAt := time.Date(2026, 12, 11, 10, 42, 0, 0, time.Local)
	out := RenderPRBoardWithWidth([]RepoPRs{
		{
			Repo:             "gofastercloud/bordersquirrel",
			RateLimitResetAt: resetAt,
			PRs: []gh.PRItem{
				{
					Number:      239,
					Title:       "Reduce GitHub REST polling pressure",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/239",
					HeadRefName: "feat/gh-ratelimit-cache-239",
					State:       "OPEN",
					UpdatedAt:   now.Add(-2 * time.Minute),
				},
			},
		},
	}, now, 100)
	plain := stripTerminalEscapesForTest(out)
	if !strings.Contains(plain, "rate-limited — resets 10:42") {
		t.Fatalf("expected rate-limit banner in PR board:\n%s", plain)
	}
	if !strings.Contains(plain, "#239") || !strings.Contains(plain, "OPEN PULL REQUESTS (1)") {
		t.Fatalf("expected cached PR #239 to remain visible when rate-limited:\n%s", plain)
	}
}
