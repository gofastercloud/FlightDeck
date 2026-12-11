package bsq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	ghClientUserAgent        = "bordersquirrel-bsq"
	ghClientAPIVersion       = "2022-11-28"
	ghClientAcceptHeader     = "application/vnd.github+json"
	ghClientMaxRespBytes     = 4 << 20 // 4 MiB bounded read
	ghClientMaxErrMsgBytes   = 256
	ghClientMaxTimelinePages = 5
)

// GHClient is a pure-stdlib GitHub REST API v3 client backed by a TokenProvider.
type GHClient struct {
	baseURL    string
	tokens     TokenProvider
	httpClient *http.Client
	Cache      *GHCache
}

// NewGHClient constructs a GHClient targeting baseURL (defaulting to https://api.github.com).
func NewGHClient(baseURL string, tokens TokenProvider, httpClient *http.Client) *GHClient {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = defaultGHAPIBaseURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &GHClient{
		baseURL:    base,
		tokens:     tokens,
		httpClient: httpClient,
		Cache:      NewGHCache(GHCacheOptions{}),
	}
}

// GHPullRequest represents a single GitHub pull request returned by GET /repos/{owner}/{repo}/pulls/{number}.
type GHPullRequest struct {
	Number            int        `json:"number"`
	Title             string     `json:"title"`
	HTMLURL           string     `json:"html_url"`
	State             string     `json:"state"`
	Draft             bool       `json:"draft"`
	HeadRef           string     `json:"head_ref"`
	HeadSHA           string     `json:"head_sha"`
	BaseRef           string     `json:"base_ref"`
	HeadRepoFullName  string     `json:"head_repo_full_name,omitempty"`
	BaseRepoFullName  string     `json:"base_repo_full_name,omitempty"`
	IsFork            bool       `json:"is_fork,omitempty"`
	AuthorLogin       string     `json:"author_login,omitempty"`
	AuthorType        string     `json:"author_type,omitempty"`
	AuthorAssociation string     `json:"author_association,omitempty"`
	Additions         int        `json:"additions,omitempty"`
	Deletions         int        `json:"deletions,omitempty"`
	ChangedFiles      int        `json:"changed_files,omitempty"`
	Mergeable         *bool      `json:"mergeable,omitempty"`
	MergeableState    string     `json:"mergeable_state,omitempty"`
	Merged            bool       `json:"merged"`
	MergedAt          *time.Time `json:"merged_at,omitempty"`
	UpdatedAt         time.Time  `json:"updated_at"`
	Body              string     `json:"body"`
}

// TimelineActor identifies the GitHub actor on an issue or PR timeline event.
type TimelineActor struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// TimelineLabel identifies the label attached or removed in a timeline event.
type TimelineLabel struct {
	Name string `json:"name"`
}

// TimelineEvent represents an event from GET /repos/{owner}/{repo}/issues/{number}/timeline.
type TimelineEvent struct {
	Event     string         `json:"event"`
	CreatedAt time.Time      `json:"created_at"`
	Actor     TimelineActor  `json:"actor"`
	Label     *TimelineLabel `json:"label,omitempty"`
}

// GHIssueDetail represents an issue with author provenance and body for read-only triage.
type GHIssueDetail struct {
	Number            int          `json:"number"`
	Title             string       `json:"title"`
	HTMLURL           string       `json:"html_url"`
	State             string       `json:"state"`
	Body              string       `json:"body"`
	AuthorLogin       string       `json:"author_login,omitempty"`
	AuthorType        string       `json:"author_type,omitempty"`
	AuthorAssociation string       `json:"author_association,omitempty"`
	Labels            []IssueLabel `json:"labels,omitempty"`
	UpdatedAt         time.Time    `json:"updated_at"`
}

// GHMergeRequest configures PUT /repos/{owner}/{repo}/pulls/{number}/merge.
type GHMergeRequest struct {
	MergeMethod   string `json:"merge_method,omitempty"`
	SHA           string `json:"sha,omitempty"`
	CommitTitle   string `json:"commit_title,omitempty"`
	CommitMessage string `json:"commit_message,omitempty"`
}

// GHReviewComment represents a pull request review comment.
type GHReviewComment struct {
	ID        int64     `json:"id"`
	Path      string    `json:"path"`
	Line      int       `json:"line,omitempty"`
	Body      string    `json:"body"`
	HTMLURL   string    `json:"html_url"`
	UserLogin string    `json:"user_login,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// GHCheckSuite represents a GitHub check suite on a commit ref.
type GHCheckSuite struct {
	ID         int64     `json:"id"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	HeadBranch string    `json:"head_branch"`
	HeadSHA    string    `json:"head_sha"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// GHCheckRun represents a GitHub check run on a commit ref.
type GHCheckRun struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	HTMLURL     string    `json:"html_url"`
	HeadSHA     string    `json:"head_sha"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

// GHIssueListOpts configures ListIssues.
type GHIssueListOpts struct {
	State  string
	Labels []string
	Limit  int
}

// ResolveGitHubRepo resolves the GitHub (owner, repo) pair from `git remote get-url origin` in workdir.
func ResolveGitHubRepo(workdir string) (string, string, error) {
	args := []string{"remote", "get-url", "origin"}
	if wd := strings.TrimSpace(workdir); wd != "" {
		args = append([]string{"-C", wd}, args...)
	}
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return "", "", fmt.Errorf("git remote get-url origin: %s", msg)
	}
	return ParseGitHubRemoteURL(string(out))
}

// ParseGitHubRemoteURL extracts (owner, repo) from an HTTPS or SSH GitHub remote URL.
func ParseGitHubRemoteURL(rawURL string) (string, string, error) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "", "", errors.New("empty git remote URL")
	}

	var pathPart string
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", "", fmt.Errorf("parse git remote URL %q: %w", s, err)
		}
		pathPart = strings.TrimPrefix(u.Path, "/")
	} else if idx := strings.IndexByte(s, ':'); idx > 0 && !strings.Contains(s[:idx], "/") {
		// SCP-style SSH remote: git@github.com:owner/repo.git
		pathPart = s[idx+1:]
	} else {
		return "", "", fmt.Errorf("unsupported git remote URL %q", s)
	}

	pathPart = strings.TrimSuffix(strings.Trim(pathPart, "/"), ".git")
	parts := strings.Split(pathPart, "/")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("cannot extract owner/repo from remote %q", s)
	}
	owner := strings.TrimSpace(parts[len(parts)-2])
	repo := strings.TrimSpace(parts[len(parts)-1])
	if owner == "" || repo == "" {
		return "", "", fmt.Errorf("invalid owner/repo in remote %q", s)
	}
	return owner, repo, nil
}

// VerifyInstallation verifies that the configured token can access /installation/repositories?per_page=1.
func (c *GHClient) VerifyInstallation(ctx context.Context) error {
	var payload struct {
		TotalCount int `json:"total_count"`
	}
	return c.doJSON(ctx, http.MethodGet, "/installation/repositories?per_page=1", nil, &payload)
}

// ListPullRequests lists pull requests for owner/repo.
// state may be "open", "closed", "all", or "merged".
func (c *GHClient) ListPullRequests(ctx context.Context, owner, repo, state string, limit int) ([]PRItem, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	wantMerged := strings.EqualFold(strings.TrimSpace(state), "merged")
	apiState := strings.ToLower(strings.TrimSpace(state))
	switch apiState {
	case "", "open":
		apiState = "open"
	case "merged", "closed":
		apiState = "closed"
	case "all":
		apiState = "all"
	default:
		apiState = "open"
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	path := fmt.Sprintf("/repos/%s/%s/pulls?state=%s&sort=updated&direction=desc&per_page=%d",
		url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(apiState), limit)

	var raw []struct {
		Number    int        `json:"number"`
		Title     string     `json:"title"`
		HTMLURL   string     `json:"html_url"`
		State     string     `json:"state"`
		Draft     bool       `json:"draft"`
		UpdatedAt time.Time  `json:"updated_at"`
		MergedAt  *time.Time `json:"merged_at"`
		Body      string     `json:"body"`
		Head      struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}

	items := make([]PRItem, 0, len(raw))
	for _, r := range raw {
		if wantMerged && (r.MergedAt == nil || r.MergedAt.IsZero()) {
			continue
		}
		prState := strings.ToUpper(strings.TrimSpace(r.State))
		var mergedAt time.Time
		if r.MergedAt != nil && !r.MergedAt.IsZero() {
			mergedAt = *r.MergedAt
			prState = "MERGED"
		}
		item := PRItem{
			Number:      r.Number,
			Title:       r.Title,
			URL:         r.HTMLURL,
			HeadRefName: r.Head.Ref,
			HeadRefOid:  r.Head.SHA,
			BaseRefName: r.Base.Ref,
			IsDraft:     r.Draft,
			State:       prState,
			UpdatedAt:   r.UpdatedAt,
			MergedAt:    mergedAt,
			Body:        r.Body,
		}
		if wantMerged {
			if comments, err := c.listIssueComments(ctx, owner, repo, r.Number); err == nil {
				item.Comments = comments
			}
			if reviews, err := c.listPullReviews(ctx, owner, repo, r.Number); err == nil {
				item.Reviews = reviews
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func (c *GHClient) listIssueComments(ctx context.Context, owner, repo string, number int) ([]PRTextEntry, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments?per_page=100",
		url.PathEscape(owner), url.PathEscape(repo), number)
	var raw []struct {
		Body string `json:"body"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]PRTextEntry, 0, len(raw))
	for _, cmt := range raw {
		out = append(out, PRTextEntry{Body: cmt.Body})
	}
	return out, nil
}

func (c *GHClient) listPullReviews(ctx context.Context, owner, repo string, number int) ([]PRTextEntry, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews?per_page=100",
		url.PathEscape(owner), url.PathEscape(repo), number)
	var raw []struct {
		Body  string `json:"body"`
		State string `json:"state"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]PRTextEntry, 0, len(raw))
	for _, rev := range raw {
		out = append(out, PRTextEntry{Body: rev.Body, State: rev.State})
	}
	return out, nil
}

// GetPullRequest fetches a single pull request including head SHA, mergeable state, and provenance.
func (c *GHClient) GetPullRequest(ctx context.Context, owner, repo string, number int) (GHPullRequest, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return GHPullRequest{}, err
	}
	if number <= 0 {
		return GHPullRequest{}, fmt.Errorf("invalid pull request number %d", number)
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	var raw rawGHPullRequest
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return GHPullRequest{}, err
	}
	return raw.toGHPullRequest(), nil
}

// ListPullRequestsWithProvenance lists pull requests for owner/repo including
// fork provenance and author metadata.
func (c *GHClient) ListPullRequestsWithProvenance(ctx context.Context, owner, repo, state string, limit int) ([]GHPullRequest, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	apiState := strings.ToLower(strings.TrimSpace(state))
	switch apiState {
	case "", "open":
		apiState = "open"
	case "closed", "all":
	default:
		apiState = "open"
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls?state=%s&sort=updated&direction=desc&per_page=%d",
		url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(apiState), limit)
	var raw []rawGHPullRequest
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]GHPullRequest, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.toGHPullRequest())
	}
	return out, nil
}

type rawGHPullRequest struct {
	Number            int        `json:"number"`
	Title             string     `json:"title"`
	HTMLURL           string     `json:"html_url"`
	State             string     `json:"state"`
	Draft             bool       `json:"draft"`
	Additions         int        `json:"additions"`
	Deletions         int        `json:"deletions"`
	ChangedFiles      int        `json:"changed_files"`
	Mergeable         *bool      `json:"mergeable"`
	MergeableState    string     `json:"mergeable_state"`
	Merged            bool       `json:"merged"`
	MergedAt          *time.Time `json:"merged_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	Body              string     `json:"body"`
	AuthorAssociation string     `json:"author_association"`
	User              struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

func (raw rawGHPullRequest) toGHPullRequest() GHPullRequest {
	var headRepo, baseRepo string
	if raw.Head.Repo != nil {
		headRepo = strings.TrimSpace(raw.Head.Repo.FullName)
	}
	if raw.Base.Repo != nil {
		baseRepo = strings.TrimSpace(raw.Base.Repo.FullName)
	}
	isFork := headRepo == "" || !strings.EqualFold(headRepo, baseRepo)
	return GHPullRequest{
		Number:            raw.Number,
		Title:             raw.Title,
		HTMLURL:           raw.HTMLURL,
		State:             raw.State,
		Draft:             raw.Draft,
		HeadRef:           raw.Head.Ref,
		HeadSHA:           raw.Head.SHA,
		BaseRef:           raw.Base.Ref,
		HeadRepoFullName:  headRepo,
		BaseRepoFullName:  baseRepo,
		IsFork:            isFork,
		AuthorLogin:       strings.TrimSpace(raw.User.Login),
		AuthorType:        strings.TrimSpace(raw.User.Type),
		AuthorAssociation: strings.TrimSpace(raw.AuthorAssociation),
		Additions:         raw.Additions,
		Deletions:         raw.Deletions,
		ChangedFiles:      raw.ChangedFiles,
		Mergeable:         raw.Mergeable,
		MergeableState:    raw.MergeableState,
		Merged:            raw.Merged,
		MergedAt:          raw.MergedAt,
		UpdatedAt:         raw.UpdatedAt,
		Body:              raw.Body,
	}
}

// ListIssueTimeline lists timeline events for issue or PR #number with bounded pagination.
func (c *GHClient) ListIssueTimeline(ctx context.Context, owner, repo string, number int) ([]TimelineEvent, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if number <= 0 {
		return nil, fmt.Errorf("invalid issue/PR number %d", number)
	}
	var all []TimelineEvent
	for page := 1; page <= ghClientMaxTimelinePages; page++ {
		path := fmt.Sprintf("/repos/%s/%s/issues/%d/timeline?per_page=100&page=%d",
			url.PathEscape(owner), url.PathEscape(repo), number, page)
		var batch []TimelineEvent
		if err := c.doJSON(ctx, http.MethodGet, path, nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			break
		}
	}
	return all, nil
}

// ListIssueTimelineViaGHCLI fetches issue/PR timeline events using `gh api` CLI
// when GHClient REST mode is not active.
func ListIssueTimelineViaGHCLI(ctx context.Context, workdir, owner, repo string, number int) ([]TimelineEvent, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if number <= 0 {
		return nil, fmt.Errorf("invalid issue/PR number %d", number)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var all []TimelineEvent
	for page := 1; page <= ghClientMaxTimelinePages; page++ {
		endpoint := fmt.Sprintf("repos/%s/%s/issues/%d/timeline?per_page=100&page=%d",
			url.PathEscape(owner), url.PathEscape(repo), number, page)
		out, err := RunGHOutput(ctx, GHExecOptions{Workdir: workdir, Repos: []string{owner + "/" + repo}},
			"api", "-H", "Accept: "+ghClientAcceptHeader, endpoint,
		)
		if err != nil {
			return nil, fmt.Errorf("gh api %s: %w", endpoint, err)
		}
		var batch []TimelineEvent
		if err := json.Unmarshal(out, &batch); err != nil {
			return nil, fmt.Errorf("decode gh api timeline: %w", err)
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			break
		}
	}
	return all, nil
}

// GetIssueDetail fetches a single issue with author provenance and body for read-only triage.
func (c *GHClient) GetIssueDetail(ctx context.Context, owner, repo string, number int) (GHIssueDetail, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return GHIssueDetail{}, err
	}
	if number <= 0 {
		return GHIssueDetail{}, fmt.Errorf("invalid issue number %d", number)
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	var raw struct {
		Number            int          `json:"number"`
		Title             string       `json:"title"`
		HTMLURL           string       `json:"html_url"`
		State             string       `json:"state"`
		Body              string       `json:"body"`
		AuthorAssociation string       `json:"author_association"`
		Labels            []IssueLabel `json:"labels"`
		UpdatedAt         time.Time    `json:"updated_at"`
		User              struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return GHIssueDetail{}, err
	}
	return GHIssueDetail{
		Number:            raw.Number,
		Title:             raw.Title,
		HTMLURL:           raw.HTMLURL,
		State:             strings.ToUpper(strings.TrimSpace(raw.State)),
		Body:              raw.Body,
		AuthorLogin:       strings.TrimSpace(raw.User.Login),
		AuthorType:        strings.TrimSpace(raw.User.Type),
		AuthorAssociation: strings.TrimSpace(raw.AuthorAssociation),
		Labels:            raw.Labels,
		UpdatedAt:         raw.UpdatedAt,
	}, nil
}

// CommentPullRequest posts an issue comment on pull request #number.
func (c *GHClient) CommentPullRequest(ctx context.Context, owner, repo string, number int, body string) error {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return err
	}
	if number <= 0 {
		return fmt.Errorf("invalid pull request number %d", number)
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", url.PathEscape(owner), url.PathEscape(repo), number)
	return c.doJSON(ctx, http.MethodPost, path, map[string]string{"body": body}, nil)
}

// MergePullRequest merges pull request #number via PUT /repos/{owner}/{repo}/pulls/{number}/merge.
func (c *GHClient) MergePullRequest(ctx context.Context, owner, repo string, number int, req GHMergeRequest) error {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return err
	}
	if number <= 0 {
		return fmt.Errorf("invalid pull request number %d", number)
	}
	method := strings.ToLower(strings.TrimSpace(req.MergeMethod))
	switch method {
	case "squash", "merge", "rebase":
	default:
		method = DefaultMQMergeMethod
	}
	req.MergeMethod = method
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", url.PathEscape(owner), url.PathEscape(repo), number)
	return c.doJSON(ctx, http.MethodPut, path, req, nil)
}

// ListPRReviewComments lists line-level review comments on pull request #number.
func (c *GHClient) ListPRReviewComments(ctx context.Context, owner, repo string, number int) ([]GHReviewComment, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if number <= 0 {
		return nil, fmt.Errorf("invalid pull request number %d", number)
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/comments?per_page=100", url.PathEscape(owner), url.PathEscape(repo), number)
	var raw []struct {
		ID        int64     `json:"id"`
		Path      string    `json:"path"`
		Line      int       `json:"line"`
		Body      string    `json:"body"`
		HTMLURL   string    `json:"html_url"`
		CreatedAt time.Time `json:"created_at"`
		UpdatedAt time.Time `json:"updated_at"`
		User      struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]GHReviewComment, 0, len(raw))
	for _, r := range raw {
		out = append(out, GHReviewComment{
			ID:        r.ID,
			Path:      r.Path,
			Line:      r.Line,
			Body:      r.Body,
			HTMLURL:   r.HTMLURL,
			UserLogin: r.User.Login,
			CreatedAt: r.CreatedAt,
			UpdatedAt: r.UpdatedAt,
		})
	}
	return out, nil
}

// ListCheckSuites lists GitHub check suites for a commit ref.
func (c *GHClient) ListCheckSuites(ctx context.Context, owner, repo, ref string) ([]GHCheckSuite, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("ref is required")
	}
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/check-suites?per_page=100",
		url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(ref))
	var payload struct {
		CheckSuites []GHCheckSuite `json:"check_suites"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &payload); err != nil {
		return nil, err
	}
	return payload.CheckSuites, nil
}

// ListCheckRunsForRef lists GitHub check runs for a commit ref.
func (c *GHClient) ListCheckRunsForRef(ctx context.Context, owner, repo, ref string) ([]GHCheckRun, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("ref is required")
	}
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs?per_page=100",
		url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(ref))
	var payload struct {
		CheckRuns []GHCheckRun `json:"check_runs"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &payload); err != nil {
		return nil, err
	}
	return payload.CheckRuns, nil
}

// ListRecentFailedCheckRuns lists recent failed check runs on the repository's default HEAD.
func (c *GHClient) ListRecentFailedCheckRuns(ctx context.Context, owner, repo string) ([]GHCheckRun, error) {
	runs, err := c.ListCheckRunsForRef(ctx, owner, repo, "HEAD")
	if err != nil {
		return nil, err
	}
	var failed []GHCheckRun
	for _, r := range runs {
		switch strings.ToLower(strings.TrimSpace(r.Conclusion)) {
		case "failure", "timed_out", "cancelled", "action_required", "startup_failure":
			failed = append(failed, r)
		}
	}
	return failed, nil
}

// ListIssues lists issues for owner/repo, filtering out pull requests returned by /issues.
func (c *GHClient) ListIssues(ctx context.Context, owner, repo string, opts GHIssueListOpts) ([]IssueItem, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	state := strings.ToLower(strings.TrimSpace(opts.State))
	if state == "" {
		state = "open"
	}
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	q := url.Values{}
	q.Set("state", state)
	q.Set("per_page", strconv.Itoa(limit))
	if len(opts.Labels) > 0 {
		q.Set("labels", strings.Join(opts.Labels, ","))
	}

	path := fmt.Sprintf("/repos/%s/%s/issues?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	var raw []struct {
		Number      int             `json:"number"`
		Title       string          `json:"title"`
		HTMLURL     string          `json:"html_url"`
		Labels      []IssueLabel    `json:"labels"`
		Milestone   *IssueMilestone `json:"milestone"`
		State       string          `json:"state"`
		UpdatedAt   time.Time       `json:"updated_at"`
		PullRequest json.RawMessage `json:"pull_request,omitempty"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}

	items := make([]IssueItem, 0, len(raw))
	for _, r := range raw {
		// GitHub's /issues endpoint includes pull requests; filter them out.
		if len(r.PullRequest) > 0 && string(r.PullRequest) != "null" {
			continue
		}
		items = append(items, IssueItem{
			Number:    r.Number,
			Title:     r.Title,
			URL:       r.HTMLURL,
			Labels:    r.Labels,
			Milestone: r.Milestone,
			State:     strings.ToUpper(strings.TrimSpace(r.State)),
			UpdatedAt: r.UpdatedAt,
		})
	}
	return items, nil
}

func (c *GHClient) doJSON(ctx context.Context, method, path string, reqBody any, out any) error {
	if c == nil {
		return errors.New("GHClient is nil")
	}
	if c.tokens == nil {
		return errors.New("GHClient has no TokenProvider")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	endpoint := c.baseURL + path
	isGET := method == http.MethodGet
	cache := c.Cache
	now := time.Now()
	if cache != nil && cache.now != nil {
		now = cache.now()
	}

	var cachedEntry GHCacheEntry
	var hasCached bool
	if isGET && cache != nil {
		cachedEntry, hasCached = cache.GetEntry(endpoint)
		if rlState, blocked := cache.IsBlocked(c.baseURL, now); blocked {
			if hasCached {
				return decodeGHJSON(method, path, cachedEntry.Body, out)
			}
			return &GHRateLimitError{
				ResetAt:    rlState.ResetAt,
				Remaining:  rlState.Remaining,
				Limit:      rlState.Limit,
				RetryAfter: rlState.RetryAfter,
				Message:    rlState.Reason,
			}
		}
		if hasCached && !IsGHForceRefresh(ctx) && cache.IsFresh(cachedEntry, now) {
			return decodeGHJSON(method, path, cachedEntry.Body, out)
		}
	}

	tok, err := c.tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("acquire GitHub token: %w", err)
	}

	var bodyReader io.Reader
	if reqBody != nil {
		encoded, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal GitHub request: %w", err)
		}
		bodyReader = bytes.NewReader(encoded)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return fmt.Errorf("build GitHub HTTP request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+tok)
	httpReq.Header.Set("Accept", ghClientAcceptHeader)
	httpReq.Header.Set("X-GitHub-Api-Version", ghClientAPIVersion)
	httpReq.Header.Set("User-Agent", ghClientUserAgent)
	if reqBody != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if isGET && hasCached && strings.TrimSpace(cachedEntry.ETag) != "" {
		httpReq.Header.Set("If-None-Match", cachedEntry.ETag)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("GitHub API %s %s: %w", method, stripQuery(path), err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, ghClientMaxRespBytes))
	if err != nil {
		return fmt.Errorf("read GitHub API response (%s %s): %w", method, stripQuery(path), err)
	}

	var rlState GHRateLimitState
	if cache != nil {
		var isHTTPBlocked bool
		rlState, isHTTPBlocked, _ = cache.UpdateRateLimitFromResponse(c.baseURL, resp, respBytes, now)
		if isHTTPBlocked {
			if isGET && hasCached {
				return decodeGHJSON(method, path, cachedEntry.Body, out)
			}
			return &GHRateLimitError{
				ResetAt:    rlState.ResetAt,
				Remaining:  rlState.Remaining,
				Limit:      rlState.Limit,
				RetryAfter: rlState.RetryAfter,
				Message:    extractGHAPIErrorMessage(respBytes),
			}
		}
	}

	if isGET && hasCached && resp.StatusCode == http.StatusNotModified {
		cachedEntry.FetchedAt = now
		if rlState.UpdatedAt.Equal(now) {
			cachedEntry.Remaining = rlState.Remaining
			cachedEntry.ResetAt = rlState.ResetAt
		}
		if cache != nil {
			_ = cache.PutEntry(endpoint, cachedEntry)
		}
		return decodeGHJSON(method, path, cachedEntry.Body, out)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := extractGHAPIErrorMessage(respBytes)
		if msg == "" {
			return fmt.Errorf("GitHub API %s %s failed with HTTP %d", method, stripQuery(path), resp.StatusCode)
		}
		return fmt.Errorf("GitHub API %s %s failed with HTTP %d: %s", method, stripQuery(path), resp.StatusCode, msg)
	}

	if isGET && cache != nil {
		_ = cache.PutEntry(endpoint, GHCacheEntry{
			URL:        endpoint,
			ETag:       strings.TrimSpace(resp.Header.Get("ETag")),
			Body:       respBytes,
			FetchedAt:  now,
			StatusCode: resp.StatusCode,
			Remaining:  rlState.Remaining,
			ResetAt:    rlState.ResetAt,
		})
	}

	return decodeGHJSON(method, path, respBytes, out)
}

func decodeGHJSON(method, path string, raw []byte, out any) error {
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode GitHub API response (%s %s): %w", method, stripQuery(path), err)
		}
	}
	return nil
}

func validateOwnerRepo(owner, repo string) error {
	if strings.TrimSpace(owner) == "" || strings.TrimSpace(repo) == "" {
		return errors.New("owner and repo are required")
	}
	return nil
}

func stripQuery(path string) string {
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		return path[:idx]
	}
	return path
}

func extractGHAPIErrorMessage(body []byte) string {
	var errObj struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &errObj); err == nil && strings.TrimSpace(errObj.Message) != "" {
		msg := strings.TrimSpace(errObj.Message)
		if len(msg) > ghClientMaxErrMsgBytes {
			return msg[:ghClientMaxErrMsgBytes] + "..."
		}
		return msg
	}
	msg := strings.TrimSpace(string(body))
	if len(msg) > ghClientMaxErrMsgBytes {
		return msg[:ghClientMaxErrMsgBytes] + "..."
	}
	return msg
}
