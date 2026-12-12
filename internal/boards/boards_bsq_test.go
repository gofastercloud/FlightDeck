package boards

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/gh"
)

func TestRenderPRBoard(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 30, 0, 0, time.UTC)
	out := RenderPRBoard([]RepoPRs{
		{
			Repo: "gofastercloud/bordersquirrel",
			PRs: []gh.PRItem{
				{
					Number:      7,
					Title:       "Go-native dashboard",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/7",
					HeadRefName: "feat/go-dash",
					UpdatedAt:   now.Add(-5 * time.Minute),
				},
			},
		},
		{Repo: "gofastercloud/empty"},
	}, now)

	for _, want := range []string{"OPEN PULL REQUESTS (1)", "press r to refresh", "#7", "Go-native dashboard", "No open pull requests."} {
		if !strings.Contains(out, want) {
			t.Errorf("PR board missing %q:\n%s", want, out)
		}
	}
}

func TestRenderPRBoardRecentlyMerged(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 30, 0, 0, time.UTC)
	out := RenderPRBoard([]RepoPRs{
		{
			Repo: "gofastercloud/bordersquirrel",
			PRs: []gh.PRItem{
				{
					Number:      11,
					Title:       "Active feature",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/11",
					HeadRefName: "feat/active",
					State:       "OPEN",
					UpdatedAt:   now.Add(-2 * time.Minute),
				},
				{
					Number:      10,
					Title:       "CTO merged feature",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/10",
					HeadRefName: "feat/cto-merged",
					State:       "MERGED",
					MergedAt:    now.Add(-2 * time.Minute),
					Comments:    []gh.PRTextEntry{{Body: "Approved by CTO"}},
				},
				{
					Number:      9,
					Title:       "Owner merged hotfix",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/9",
					HeadRefName: "fix/owner",
					State:       "MERGED",
					MergedAt:    now.Add(-4 * time.Minute),
				},
				{
					Number:      8,
					Title:       "Expired merged PR",
					URL:         "https://github.com/gofastercloud/bordersquirrel/pull/8",
					HeadRefName: "feat/old",
					State:       "MERGED",
					MergedAt:    now.Add(-6 * time.Minute),
				},
			},
		},
		{
			Repo: "gofastercloud/expired-only",
			PRs: []gh.PRItem{
				{
					Number:      3,
					Title:       "Old merged PR",
					URL:         "https://github.com/gofastercloud/expired-only/pull/3",
					HeadRefName: "feat/expired",
					State:       "MERGED",
					MergedAt:    now.Add(-10 * time.Minute),
				},
			},
		},
	}, now)

	for _, want := range []string{
		"OPEN PULL REQUESTS (1)",
		"#11", "Active feature",
		"#10", "CTO merged feature", "MERGED", "Approved by CTO",
		"#9", "Owner merged hotfix", "Approved by Owner",
		"No open pull requests.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("PR board missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"#8", "Expired merged PR", "#3", "Old merged PR"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("PR board should hide expired merged PR %q:\n%s", unwanted, out)
		}
	}
}

func TestMergeApprovalLabel(t *testing.T) {
	cases := []struct {
		name string
		pr   gh.PRItem
		want string
	}{
		{
			name: "comment marker",
			pr:   gh.PRItem{Comments: []gh.PRTextEntry{{Body: "LGTM — Approved by CTO"}}},
			want: "Approved by CTO",
		},
		{
			name: "review marker",
			pr:   gh.PRItem{Reviews: []gh.PRTextEntry{{Body: "approved by cto", State: "APPROVED"}}},
			want: "Approved by CTO",
		},
		{
			name: "body marker case-insensitive",
			pr:   gh.PRItem{Body: "Merged by CTO after checks passed."},
			want: "Approved by CTO",
		},
		{
			name: "owner fallback",
			pr:   gh.PRItem{Body: "Merged manually", Comments: []gh.PRTextEntry{{Body: "Looks good"}}},
			want: "Approved by Owner",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MergeApprovalLabel(tc.pr); got != tc.want {
				t.Fatalf("MergeApprovalLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRepoFingerprintGreenfield(t *testing.T) {
	dir := t.TempDir()
	fp0 := RepoFingerprint(dir)
	if fp0 != "" {
		t.Fatalf("expected empty fingerprint for empty dir, got %q", fp0)
	}
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/x\n"), 0o644)
	fp1 := RepoFingerprint(dir)
	if fp1 == "" {
		t.Fatalf("expected non-empty fingerprint after creating go.mod")
	}
	_ = os.WriteFile(filepath.Join(dir, ".bsq.env"), []byte("BSQ_TEST_CMD=true\n"), 0o644)
	fp2 := RepoFingerprint(dir)
	if fp2 == "" || fp2 == fp1 {
		t.Fatalf("expected fingerprint to change after adding .bsq.env: fp1=%q fp2=%q", fp1, fp2)
	}
	_ = os.WriteFile(filepath.Join(dir, "bsq.env"), []byte("BSQ_TEST_CMD=true\n"), 0o644)
	fp3 := RepoFingerprint(dir)
	if fp3 == "" || fp3 == fp2 {
		t.Fatalf("expected fingerprint to change after adding bsq.env: fp2=%q fp3=%q", fp2, fp3)
	}
}

func TestRunTestBoardTimeout(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	code := RunTestBoard(dir, "sleep 5", time.Second, 150*time.Millisecond, true, &out)
	if code != 124 {
		t.Fatalf("expected exit code 124 on timeout, got %d", code)
	}
	if !strings.Contains(out.String(), "▲ TIMEOUT") {
		t.Fatalf("expected amber TIMEOUT badge in output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "timed out after") {
		t.Fatalf("expected timeout notice in output:\n%s", out.String())
	}
}

func TestRunPRBoardDynamicDetect(t *testing.T) {
	var out bytes.Buffer
	detected := false
	detect := func() []string {
		detected = true
		return []string{"gofastercloud/qaudit"}
	}
	fetcher := func(repo string) ([]gh.PRItem, error) {
		return []gh.PRItem{{Number: 1, Title: "Initial PR", HeadRefName: "main"}}, nil
	}
	RunPRBoard(nil, detect, time.Second, true, &out, fetcher)
	if !detected {
		t.Fatalf("expected detect callback to be invoked when repos is empty")
	}
	if !strings.Contains(out.String(), "gofastercloud/qaudit") || !strings.Contains(out.String(), "Initial PR") {
		t.Fatalf("expected dynamically detected repo PR in output:\n%s", out.String())
	}
}
