package gh

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// IssueLabel represents a GitHub issue label returned by `gh issue list --json`.
type IssueLabel struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

// IssueMilestone represents a GitHub issue milestone returned by `gh issue list --json`.
type IssueMilestone struct {
	Title  string `json:"title"`
	Number int    `json:"number,omitempty"`
	State  string `json:"state,omitempty"`
}

// IssueItem represents one GitHub issue returned by `gh issue list --json`.
type IssueItem struct {
	Number    int             `json:"number"`
	Title     string          `json:"title"`
	URL       string          `json:"url"`
	Labels    []IssueLabel    `json:"labels"`
	Milestone *IssueMilestone `json:"milestone"`
	State     string          `json:"state"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// PRTextEntry represents a PR comment or review entry returned by `gh pr list --json`.
type PRTextEntry struct {
	Body  string `json:"body"`
	State string `json:"state,omitempty"`
}

// PRStatusCheck represents an entry in GitHub's `statusCheckRollup` field.
type PRStatusCheck struct {
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
	Context    string `json:"context,omitempty"`
	State      string `json:"state,omitempty"`
}

// PRFile represents a changed file entry returned by `gh pr list --json files`.
type PRFile struct {
	Path      string `json:"path"`
	Additions int    `json:"additions,omitempty"`
	Deletions int    `json:"deletions,omitempty"`
}

// PRItem represents one GitHub pull request returned by `gh pr list --json`.
type PRItem struct {
	Number            int             `json:"number"`
	Title             string          `json:"title"`
	URL               string          `json:"url"`
	HeadRefName       string          `json:"headRefName"`
	HeadRefOid        string          `json:"headRefOid,omitempty"`
	BaseRefName       string          `json:"baseRefName,omitempty"`
	MergeStateStatus  string          `json:"mergeStateStatus,omitempty"`
	StatusCheckRollup []PRStatusCheck `json:"statusCheckRollup,omitempty"`
	Files             []PRFile        `json:"files,omitempty"`
	ReviewDecision    string          `json:"reviewDecision"`
	IsDraft           bool            `json:"isDraft"`
	State             string          `json:"state"`
	UpdatedAt         time.Time       `json:"updatedAt"`
	MergedAt          time.Time       `json:"mergedAt"`
	Body              string          `json:"body"`
	Comments          []PRTextEntry   `json:"comments"`
	Reviews           []PRTextEntry   `json:"reviews"`
	CriticBadge       string          `json:"critic_badge,omitempty"`
	MQBadge           string          `json:"mq_badge,omitempty"`
}

// RemoteBranchDeleteResult records the outcome of deleting a remote git branch.
type RemoteBranchDeleteResult struct {
	Owner          string `json:"owner"`
	Repo           string `json:"repo"`
	Branch         string `json:"branch"`
	Deleted        bool   `json:"deleted"`
	AlreadyDeleted bool   `json:"already_deleted"`
}

func normalizeBranchName(branch string) string {
	trimmed := strings.TrimSpace(branch)
	if len(trimmed) >= len("refs/heads/") && strings.EqualFold(trimmed[:len("refs/heads/")], "refs/heads/") {
		trimmed = trimmed[len("refs/heads/"):]
	}
	return strings.TrimSpace(trimmed)
}

func isProtectedBranch(branch, defaultBranch string) bool {
	norm := strings.ToLower(normalizeBranchName(branch))
	switch norm {
	case "", "main", "master", "head":
		return true
	}
	normDefault := strings.ToLower(normalizeBranchName(defaultBranch))
	return normDefault != "" && norm == normDefault
}

func escapeBranchRefPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// DeleteRemoteBranch deletes refs/heads/<branch> via c.
func (c *GHClient) DeleteRemoteBranch(ctx context.Context, owner, repo, branch string) (RemoteBranchDeleteResult, error) {
	return DeleteRemoteBranch(ctx, c, owner, repo, branch, "")
}

// DeleteRemoteBranch deletes refs/heads/<branch> via client, refusing protected branches.
func DeleteRemoteBranch(ctx context.Context, client *GHClient, owner, repo, branch, defaultBranch string) (RemoteBranchDeleteResult, error) {
	normBranch := normalizeBranchName(branch)
	if isProtectedBranch(normBranch, defaultBranch) {
		return RemoteBranchDeleteResult{}, fmt.Errorf("refusing to delete protected branch %q", branch)
	}
	path, err := ghRepoPath(owner, repo, "/git/refs/heads/%s", escapeBranchRefPath(normBranch))
	if err != nil {
		return RemoteBranchDeleteResult{}, err
	}
	resp, respBytes, err := client.doRaw(ctx, http.MethodDelete, path, nil, nil)
	if err != nil {
		return RemoteBranchDeleteResult{}, err
	}
	res := RemoteBranchDeleteResult{Owner: strings.TrimSpace(owner), Repo: strings.TrimSpace(repo), Branch: normBranch}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		res.Deleted = true
		return res, nil
	}
	msg := extractGHAPIErrorMessage(respBytes)
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode == http.StatusUnprocessableEntity && strings.Contains(strings.ToLower(msg), "reference does not exist")) {
		res.AlreadyDeleted = true
		return res, nil
	}
	return RemoteBranchDeleteResult{}, formatGHHTTPError(http.MethodDelete, path, resp.StatusCode, respBytes)
}
