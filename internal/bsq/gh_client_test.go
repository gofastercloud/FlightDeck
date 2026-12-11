package bsq

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseGitHubRemoteURL(t *testing.T) {
	cases := []struct {
		raw       string
		wantOwner string
		wantRepo  string
		wantErr   bool
	}{
		{raw: "https://github.com/gofastercloud/bordersquirrel.git", wantOwner: "gofastercloud", wantRepo: "bordersquirrel"},
		{raw: "https://github.com/gofastercloud/bordersquirrel", wantOwner: "gofastercloud", wantRepo: "bordersquirrel"},
		{raw: "https://x-access-token:tok@github.com/gofastercloud/bordersquirrel.git/", wantOwner: "gofastercloud", wantRepo: "bordersquirrel"},
		{raw: "git@github.com:gofastercloud/bordersquirrel.git", wantOwner: "gofastercloud", wantRepo: "bordersquirrel"},
		{raw: "git@github.com:gofastercloud/bordersquirrel", wantOwner: "gofastercloud", wantRepo: "bordersquirrel"},
		{raw: "ssh://git@github.com/gofastercloud/bordersquirrel.git", wantOwner: "gofastercloud", wantRepo: "bordersquirrel"},
		{raw: "", wantErr: true},
		{raw: "not-a-url", wantErr: true},
		{raw: "https://github.com/only-owner", wantErr: true},
	}

	for _, tc := range cases {
		owner, repo, err := ParseGitHubRemoteURL(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseGitHubRemoteURL(%q) = (%q, %q, nil), want error", tc.raw, owner, repo)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseGitHubRemoteURL(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if owner != tc.wantOwner || repo != tc.wantRepo {
			t.Errorf("ParseGitHubRemoteURL(%q) = (%q, %q), want (%q, %q)", tc.raw, owner, repo, tc.wantOwner, tc.wantRepo)
		}
	}
}

func TestGHClient_HeadersAndErrorSafety(t *testing.T) {
	const secretToken = "ghs_super_secret_token_never_leak"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Fatalf("Accept = %q", got)
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
			t.Fatalf("X-GitHub-Api-Version = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != "bordersquirrel-bsq" {
			t.Fatalf("User-Agent = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+secretToken {
			t.Fatalf("Authorization = %q", got)
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
	}))
	defer srv.Close()

	client := NewGHClient(srv.URL, StaticTokenProvider{Bearer: secretToken}, srv.Client())
	err := client.VerifyInstallation(context.Background())
	if err == nil {
		t.Fatal("expected error on 403")
	}
	if !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "Resource not accessible by integration") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("error leaked bearer token: %v", err)
	}
}

func TestGHClient_ListPullRequestsAndVerify(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	mergedAt := now.Add(-2 * time.Minute)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls":
			state := r.URL.Query().Get("state")
			if state == "open" {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":     12,
						"title":      "Open PR",
						"html_url":   "https://github.com/org/repo/pull/12",
						"state":      "open",
						"draft":      false,
						"updated_at": now,
						"head":       map[string]string{"ref": "feat/x", "sha": "abc123"},
						"base":       map[string]string{"ref": "main"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":     11,
					"title":      "Merged PR",
					"html_url":   "https://github.com/org/repo/pull/11",
					"state":      "closed",
					"updated_at": mergedAt,
					"merged_at":  mergedAt,
					"head":       map[string]string{"ref": "feat/y", "sha": "def456"},
					"base":       map[string]string{"ref": "main"},
				},
				{
					"number":     10,
					"title":      "Closed Unmerged PR",
					"html_url":   "https://github.com/org/repo/pull/10",
					"state":      "closed",
					"updated_at": mergedAt,
					"head":       map[string]string{"ref": "feat/z", "sha": "ghi789"},
					"base":       map[string]string{"ref": "main"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/11/comments":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"body": "Approved by CTO"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/11/reviews":
			_ = json.NewEncoder(w).Encode([]map[string]string{})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	client := NewGHClient(srv.URL, StaticTokenProvider{Bearer: "tok"}, srv.Client())
	if err := client.VerifyInstallation(context.Background()); err != nil {
		t.Fatalf("VerifyInstallation failed: %v", err)
	}

	openPRs, err := client.ListPullRequests(context.Background(), "org", "repo", "open", 10)
	if err != nil {
		t.Fatalf("ListPullRequests(open) failed: %v", err)
	}
	if len(openPRs) != 1 || openPRs[0].Number != 12 || openPRs[0].HeadRefOid != "abc123" || openPRs[0].State != "OPEN" {
		t.Fatalf("unexpected openPRs: %+v", openPRs)
	}

	mergedPRs, err := client.ListPullRequests(context.Background(), "org", "repo", "merged", 10)
	if err != nil {
		t.Fatalf("ListPullRequests(merged) failed: %v", err)
	}
	if len(mergedPRs) != 1 || mergedPRs[0].Number != 11 || mergedPRs[0].State != "MERGED" {
		t.Fatalf("unexpected mergedPRs: %+v", mergedPRs)
	}
	if MergeApprovalLabel(mergedPRs[0]) != "Approved by CTO" {
		t.Fatalf("MergeApprovalLabel = %q, want Approved by CTO", MergeApprovalLabel(mergedPRs[0]))
	}
}

func TestGHClient_GetCommentMergePR(t *testing.T) {
	var gotComment string
	var gotMerge GHMergeRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/42":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":          42,
				"title":           "Test PR",
				"html_url":        "https://github.com/org/repo/pull/42",
				"state":           "open",
				"mergeable":       true,
				"mergeable_state": "clean",
				"head":            map[string]string{"ref": "feat/42", "sha": "deadbeef"},
				"base":            map[string]string{"ref": "main"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/issues/42/comments":
			body, _ := io.ReadAll(r.Body)
			var payload map[string]string
			_ = json.Unmarshal(body, &payload)
			gotComment = payload["body"]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/org/repo/pulls/42/merge":
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &gotMerge)
			_ = json.NewEncoder(w).Encode(map[string]any{"merged": true})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	client := NewGHClient(srv.URL, StaticTokenProvider{Bearer: "tok"}, srv.Client())
	pr, err := client.GetPullRequest(context.Background(), "org", "repo", 42)
	if err != nil {
		t.Fatalf("GetPullRequest failed: %v", err)
	}
	if pr.HeadSHA != "deadbeef" || pr.HeadRef != "feat/42" || pr.BaseRef != "main" {
		t.Fatalf("unexpected PR: %+v", pr)
	}

	if err := client.CommentPullRequest(context.Background(), "org", "repo", 42, "Approved by CTO"); err != nil {
		t.Fatalf("CommentPullRequest failed: %v", err)
	}
	if gotComment != "Approved by CTO" {
		t.Fatalf("comment = %q", gotComment)
	}

	if err := client.MergePullRequest(context.Background(), "org", "repo", 42, GHMergeRequest{
		MergeMethod:   "squash",
		SHA:           "deadbeef",
		CommitMessage: "Merged PR #42\n\nBSQ-Approved-By: dave",
	}); err != nil {
		t.Fatalf("MergePullRequest failed: %v", err)
	}
	if gotMerge.MergeMethod != "squash" || gotMerge.SHA != "deadbeef" || !strings.Contains(gotMerge.CommitMessage, "BSQ-Approved-By: dave") {
		t.Fatalf("unexpected merge payload: %+v", gotMerge)
	}
}

func TestGHClient_ReviewCommentsChecksAndIssues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/7/comments":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 101, "path": "a.go", "line": 10, "body": "nit", "user": map[string]string{"login": "alice"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/commits/sha1/check-suites":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"check_suites": []map[string]any{{"id": 1, "status": "completed", "conclusion": "success"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/commits/HEAD/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"check_runs": []map[string]any{
					{"id": 1, "name": "vet", "status": "completed", "conclusion": "success"},
					{"id": 2, "name": "test", "status": "completed", "conclusion": "failure"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues":
			if r.URL.Query().Get("labels") != "P0,ready" {
				t.Fatalf("labels query = %q", r.URL.Query().Get("labels"))
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":   92,
					"title":    "Native GitHub App",
					"html_url": "https://github.com/org/repo/issues/92",
					"state":    "open",
					"labels":   []map[string]string{{"name": "P0"}},
				},
				{
					"number":       93,
					"title":        "PR disguised as issue",
					"html_url":     "https://github.com/org/repo/pull/93",
					"state":        "open",
					"pull_request": map[string]string{"url": "https://api.github.com/repos/org/repo/pulls/93"},
				},
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	client := NewGHClient(srv.URL, StaticTokenProvider{Bearer: "tok"}, srv.Client())

	reviewComments, err := client.ListPRReviewComments(context.Background(), "org", "repo", 7)
	if err != nil || len(reviewComments) != 1 || reviewComments[0].UserLogin != "alice" {
		t.Fatalf("ListPRReviewComments = %+v, err=%v", reviewComments, err)
	}

	suites, err := client.ListCheckSuites(context.Background(), "org", "repo", "sha1")
	if err != nil || len(suites) != 1 || suites[0].Conclusion != "success" {
		t.Fatalf("ListCheckSuites = %+v, err=%v", suites, err)
	}

	failedRuns, err := client.ListRecentFailedCheckRuns(context.Background(), "org", "repo")
	if err != nil || len(failedRuns) != 1 || failedRuns[0].Name != "test" {
		t.Fatalf("ListRecentFailedCheckRuns = %+v, err=%v", failedRuns, err)
	}

	issues, err := client.ListIssues(context.Background(), "org", "repo", GHIssueListOpts{
		State:  "open",
		Labels: []string{"P0", "ready"},
		Limit:  20,
	})
	if err != nil || len(issues) != 1 || issues[0].Number != 92 || issues[0].State != "OPEN" {
		t.Fatalf("ListIssues = %+v, err=%v", issues, err)
	}
}

func TestGHClient_TimelineAndPRProvenance(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Fatalf("Accept = %q", got)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/15/timeline":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"event":      "labeled",
					"created_at": now.Add(-time.Minute),
					"actor":      map[string]string{"login": "external-user", "type": "User"},
					"label":      map[string]string{"name": "bsq:ready"},
				},
				{
					"event":      "labeled",
					"created_at": now,
					"actor":      map[string]string{"login": "org", "type": "User"},
					"label":      map[string]string{"name": "bsq:ready"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/101":
			// Fork PR where head.repo != base.repo
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":             101,
				"title":              "Fork PR",
				"state":              "open",
				"author_association": "NONE",
				"user":               map[string]string{"login": "contributor", "type": "User"},
				"head":               map[string]any{"ref": "patch-1", "sha": "sha101", "repo": map[string]string{"full_name": "contributor/repo"}},
				"base":               map[string]any{"ref": "main", "repo": map[string]string{"full_name": "org/repo"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/102":
			// Deleted fork PR where head.repo is nil
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":             102,
				"title":              "Deleted fork PR",
				"state":              "open",
				"author_association": "NONE",
				"user":               map[string]string{"login": "ghost", "type": "User"},
				"head":               map[string]any{"ref": "patch-2", "sha": "sha102", "repo": nil},
				"base":               map[string]any{"ref": "main", "repo": map[string]string{"full_name": "org/repo"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":             103,
					"title":              "Bump go.mod",
					"state":              "open",
					"author_association": "CONTRIBUTOR",
					"user":               map[string]string{"login": "dependabot[bot]", "type": "Bot"},
					"head":               map[string]any{"ref": "dependabot/go", "sha": "sha103", "repo": map[string]string{"full_name": "ORG/REPO"}},
					"base":               map[string]any{"ref": "main", "repo": map[string]string{"full_name": "org/repo"}},
				},
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	client := NewGHClient(srv.URL, StaticTokenProvider{Bearer: "tok"}, srv.Client())

	tl, err := client.ListIssueTimeline(context.Background(), "org", "repo", 15)
	if err != nil {
		t.Fatalf("ListIssueTimeline: %v", err)
	}
	if len(tl) != 2 || tl[1].Actor.Login != "org" || tl[1].Label == nil || tl[1].Label.Name != "bsq:ready" {
		t.Fatalf("unexpected timeline: %+v", tl)
	}

	prFork, err := client.GetPullRequest(context.Background(), "org", "repo", 101)
	if err != nil {
		t.Fatalf("GetPullRequest 101: %v", err)
	}
	if !prFork.IsFork || prFork.HeadRepoFullName != "contributor/repo" || prFork.BaseRepoFullName != "org/repo" || prFork.AuthorLogin != "contributor" {
		t.Fatalf("unexpected fork PR provenance: %+v", prFork)
	}

	prNilHead, err := client.GetPullRequest(context.Background(), "org", "repo", 102)
	if err != nil {
		t.Fatalf("GetPullRequest 102: %v", err)
	}
	if !prNilHead.IsFork || prNilHead.HeadRepoFullName != "" {
		t.Fatalf("expected nil head.repo to set IsFork=true, got %+v", prNilHead)
	}

	prs, err := client.ListPullRequestsWithProvenance(context.Background(), "org", "repo", "open", 10)
	if err != nil {
		t.Fatalf("ListPullRequestsWithProvenance: %v", err)
	}
	if len(prs) != 1 || prs[0].IsFork || prs[0].AuthorLogin != "dependabot[bot]" || prs[0].AuthorType != "Bot" {
		t.Fatalf("unexpected ListPullRequestsWithProvenance: %+v", prs)
	}
}
