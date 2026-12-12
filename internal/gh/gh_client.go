package gh

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	ghClientUserAgent        = "bordersquirrel-bsq"
	ghClientAPIVersion       = "2022-11-28"
	GHClientAcceptHeader     = "application/vnd.github+json"
	ghClientAcceptHeader     = GHClientAcceptHeader
	ghClientMaxRespBytes     = 4 << 20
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
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &GHClient{
		baseURL:    cmp.Or(strings.TrimRight(strings.TrimSpace(baseURL), "/"), defaultGHAPIBaseURL),
		tokens:     tokens,
		httpClient: httpClient,
		Cache:      NewGHCache(GHCacheOptions{}),
	}
}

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

type TimelineActor struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type TimelineLabel struct {
	Name string `json:"name"`
}

type TimelineEvent struct {
	Event     string         `json:"event"`
	CreatedAt time.Time      `json:"created_at"`
	Actor     TimelineActor  `json:"actor"`
	Label     *TimelineLabel `json:"label,omitempty"`
}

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

type GHMergeRequest struct {
	MergeMethod   string `json:"merge_method,omitempty"`
	SHA           string `json:"sha,omitempty"`
	CommitTitle   string `json:"commit_title,omitempty"`
	CommitMessage string `json:"commit_message,omitempty"`
}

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

type GHCheckSuite struct {
	ID         int64     `json:"id"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	HeadBranch string    `json:"head_branch"`
	HeadSHA    string    `json:"head_sha"`
	UpdatedAt  time.Time `json:"updated_at"`
}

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

type GHIssueListOpts struct {
	State  string
	Labels []string
	Limit  int
}

// VerifyInstallation verifies that the configured token can access /installation/repositories?per_page=1.
func (c *GHClient) VerifyInstallation(ctx context.Context) error {
	var payload struct {
		TotalCount int `json:"total_count"`
	}
	return c.doJSON(ctx, http.MethodGet, "/installation/repositories?per_page=1", nil, &payload)
}

func ghRepoPath(owner, repo, suffix string, args ...any) (string, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return "", err
	}
	return fmt.Sprintf("/repos/%s/%s"+suffix, append([]any{url.PathEscape(owner), url.PathEscape(repo)}, args...)...), nil
}

func (c *GHClient) fetchRawPullRequests(ctx context.Context, owner, repo, state string, limit int) ([]rawGHPullRequest, error) {
	apiState := strings.ToLower(strings.TrimSpace(state))
	switch apiState {
	case "merged", "closed":
		apiState = "closed"
	case "all":
	default:
		apiState = "open"
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	path, err := ghRepoPath(owner, repo, "/pulls?state=%s&sort=updated&direction=desc&per_page=%d", url.QueryEscape(apiState), limit)
	if err != nil {
		return nil, err
	}
	var raw []rawGHPullRequest
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// ListPullRequests lists pull requests for owner/repo ("open", "closed", "all", or "merged").
func (c *GHClient) ListPullRequests(ctx context.Context, owner, repo, state string, limit int) ([]PRItem, error) {
	wantMerged := strings.EqualFold(strings.TrimSpace(state), "merged")
	raw, err := c.fetchRawPullRequests(ctx, owner, repo, state, limit)
	if err != nil {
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
			mergedAt, prState = *r.MergedAt, "MERGED"
		}
		item := PRItem{
			Number: r.Number, Title: r.Title, URL: r.HTMLURL,
			HeadRefName: r.Head.Ref, HeadRefOid: r.Head.SHA, BaseRefName: r.Base.Ref,
			IsDraft: r.Draft, State: prState, UpdatedAt: r.UpdatedAt, MergedAt: mergedAt, Body: r.Body,
		}
		if wantMerged {
			p1, _ := ghRepoPath(owner, repo, "/issues/%d/comments?per_page=100", r.Number)
			p2, _ := ghRepoPath(owner, repo, "/pulls/%d/reviews?per_page=100", r.Number)
			_ = c.doJSON(ctx, http.MethodGet, p1, nil, &item.Comments)
			_ = c.doJSON(ctx, http.MethodGet, p2, nil, &item.Reviews)
		}
		items = append(items, item)
	}
	return items, nil
}

// GetPullRequest fetches a single pull request including head SHA, mergeable state, and provenance.
func (c *GHClient) GetPullRequest(ctx context.Context, owner, repo string, number int) (GHPullRequest, error) {
	path, err := validateRepoNumberPath(owner, repo, number, "pull request", "/pulls/%d", number)
	if err != nil {
		return GHPullRequest{}, err
	}
	var raw rawGHPullRequest
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return GHPullRequest{}, err
	}
	return raw.toGHPullRequest(), nil
}

// ListPullRequestsWithProvenance lists pull requests for owner/repo including fork provenance and author metadata.
func (c *GHClient) ListPullRequestsWithProvenance(ctx context.Context, owner, repo, state string, limit int) ([]GHPullRequest, error) {
	if strings.EqualFold(strings.TrimSpace(state), "merged") {
		state = "open"
	}
	raw, err := c.fetchRawPullRequests(ctx, owner, repo, state, limit)
	if err != nil {
		return nil, err
	}
	out := make([]GHPullRequest, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.toGHPullRequest())
	}
	return out, nil
}

// RawGHPullRequest is the raw GitHub REST API pull request payload.
type RawGHPullRequest = rawGHPullRequest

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

// ToGHPullRequest converts raw into a normalized GHPullRequest.
func (raw rawGHPullRequest) ToGHPullRequest() GHPullRequest { return raw.toGHPullRequest() }

func (raw rawGHPullRequest) toGHPullRequest() GHPullRequest {
	var headRepo, baseRepo string
	if raw.Head.Repo != nil {
		headRepo = strings.TrimSpace(raw.Head.Repo.FullName)
	}
	if raw.Base.Repo != nil {
		baseRepo = strings.TrimSpace(raw.Base.Repo.FullName)
	}
	return GHPullRequest{
		Number: raw.Number, Title: raw.Title, HTMLURL: raw.HTMLURL, State: raw.State, Draft: raw.Draft,
		HeadRef: raw.Head.Ref, HeadSHA: raw.Head.SHA, BaseRef: raw.Base.Ref,
		HeadRepoFullName: headRepo, BaseRepoFullName: baseRepo,
		IsFork:      headRepo == "" || !strings.EqualFold(headRepo, baseRepo),
		AuthorLogin: strings.TrimSpace(raw.User.Login), AuthorType: strings.TrimSpace(raw.User.Type),
		AuthorAssociation: strings.TrimSpace(raw.AuthorAssociation),
		Additions:         raw.Additions, Deletions: raw.Deletions, ChangedFiles: raw.ChangedFiles,
		Mergeable: raw.Mergeable, MergeableState: raw.MergeableState,
		Merged: raw.Merged, MergedAt: raw.MergedAt, UpdatedAt: raw.UpdatedAt, Body: raw.Body,
	}
}

func paginateTimeline(owner, repo string, number int, fetch func(endpoint string) ([]TimelineEvent, error)) ([]TimelineEvent, error) {
	if err := validateRepoNumber(owner, repo, number, "issue/PR"); err != nil {
		return nil, err
	}
	var all []TimelineEvent
	for page := 1; page <= ghClientMaxTimelinePages; page++ {
		ep := fmt.Sprintf("repos/%s/%s/issues/%d/timeline?per_page=100&page=%d",
			url.PathEscape(owner), url.PathEscape(repo), number, page)
		batch, err := fetch(ep)
		if err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			break
		}
	}
	return all, nil
}

// ListIssueTimeline lists timeline events for issue or PR #number with bounded pagination.
func (c *GHClient) ListIssueTimeline(ctx context.Context, owner, repo string, number int) ([]TimelineEvent, error) {
	return paginateTimeline(owner, repo, number, func(ep string) ([]TimelineEvent, error) {
		var batch []TimelineEvent
		if err := c.doJSON(ctx, http.MethodGet, "/"+ep, nil, &batch); err != nil {
			return nil, err
		}
		return batch, nil
	})
}

// ListIssueTimelineViaGHCLI fetches issue/PR timeline events using `gh api` CLI.
func ListIssueTimelineViaGHCLI(ctx context.Context, workdir, owner, repo string, number int) ([]TimelineEvent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return paginateTimeline(owner, repo, number, func(ep string) ([]TimelineEvent, error) {
		out, err := RunGHOutput(ctx, GHExecOptions{Workdir: workdir, Repos: []string{owner + "/" + repo}},
			"api", "-H", "Accept: "+ghClientAcceptHeader, ep)
		if err != nil {
			return nil, fmt.Errorf("gh api %s: %w", ep, err)
		}
		var batch []TimelineEvent
		if err := json.Unmarshal(out, &batch); err != nil {
			return nil, fmt.Errorf("decode gh api timeline: %w", err)
		}
		return batch, nil
	})
}

// GetIssueDetail fetches a single issue with author provenance and body for read-only triage.
func (c *GHClient) GetIssueDetail(ctx context.Context, owner, repo string, number int) (GHIssueDetail, error) {
	path, err := validateRepoNumberPath(owner, repo, number, "issue", "/issues/%d", number)
	if err != nil {
		return GHIssueDetail{}, err
	}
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
		Number: raw.Number, Title: raw.Title, HTMLURL: raw.HTMLURL,
		State: strings.ToUpper(strings.TrimSpace(raw.State)), Body: raw.Body,
		AuthorLogin: strings.TrimSpace(raw.User.Login), AuthorType: strings.TrimSpace(raw.User.Type),
		AuthorAssociation: strings.TrimSpace(raw.AuthorAssociation), Labels: raw.Labels, UpdatedAt: raw.UpdatedAt,
	}, nil
}

// CommentPullRequest posts an issue comment on pull request #number.
func (c *GHClient) CommentPullRequest(ctx context.Context, owner, repo string, number int, body string) error {
	path, err := validateRepoNumberPath(owner, repo, number, "pull request", "/issues/%d/comments", number)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodPost, path, map[string]string{"body": body}, nil)
}

// MergePullRequest merges pull request #number via PUT /repos/{owner}/{repo}/pulls/{number}/merge.
func (c *GHClient) MergePullRequest(ctx context.Context, owner, repo string, number int, req GHMergeRequest) error {
	path, err := validateRepoNumberPath(owner, repo, number, "pull request", "/pulls/%d/merge", number)
	if err != nil {
		return err
	}
	method := strings.ToLower(strings.TrimSpace(req.MergeMethod))
	if !slices.Contains([]string{"squash", "merge", "rebase"}, method) {
		method = bsq.DefaultMQMergeMethod
	}
	req.MergeMethod = method
	return c.doJSON(ctx, http.MethodPut, path, req, nil)
}

// ListPRReviewComments lists line-level review comments on pull request #number.
func (c *GHClient) ListPRReviewComments(ctx context.Context, owner, repo string, number int) ([]GHReviewComment, error) {
	path, err := validateRepoNumberPath(owner, repo, number, "pull request", "/pulls/%d/comments?per_page=100", number)
	if err != nil {
		return nil, err
	}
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
			ID: r.ID, Path: r.Path, Line: r.Line, Body: r.Body,
			HTMLURL: r.HTMLURL, UserLogin: r.User.Login, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		})
	}
	return out, nil
}

func (c *GHClient) getCommitResource(ctx context.Context, owner, repo, ref, resource string, out any) error {
	if ref = strings.TrimSpace(ref); ref == "" {
		if err := validateOwnerRepo(owner, repo); err != nil {
			return err
		}
		return errors.New("ref is required")
	}
	path, err := ghRepoPath(owner, repo, "/commits/%s/%s?per_page=100", url.PathEscape(ref), resource)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodGet, path, nil, out)
}

// ListCheckSuites lists GitHub check suites for a commit ref.
func (c *GHClient) ListCheckSuites(ctx context.Context, owner, repo, ref string) ([]GHCheckSuite, error) {
	var payload struct {
		CheckSuites []GHCheckSuite `json:"check_suites"`
	}
	if err := c.getCommitResource(ctx, owner, repo, ref, "check-suites", &payload); err != nil {
		return nil, err
	}
	return payload.CheckSuites, nil
}

// ListCheckRunsForRef lists GitHub check runs for a commit ref.
func (c *GHClient) ListCheckRunsForRef(ctx context.Context, owner, repo, ref string) ([]GHCheckRun, error) {
	var payload struct {
		CheckRuns []GHCheckRun `json:"check_runs"`
	}
	if err := c.getCommitResource(ctx, owner, repo, ref, "check-runs", &payload); err != nil {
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
		if slices.Contains([]string{"failure", "timed_out", "cancelled", "action_required", "startup_failure"}, strings.ToLower(strings.TrimSpace(r.Conclusion))) {
			failed = append(failed, r)
		}
	}
	return failed, nil
}

// ListIssues lists issues for owner/repo, filtering out pull requests returned by /issues.
func (c *GHClient) ListIssues(ctx context.Context, owner, repo string, opts GHIssueListOpts) ([]IssueItem, error) {
	limit := opts.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	q := url.Values{}
	q.Set("state", cmp.Or(strings.ToLower(strings.TrimSpace(opts.State)), "open"))
	q.Set("per_page", strconv.Itoa(limit))
	if len(opts.Labels) > 0 {
		q.Set("labels", strings.Join(opts.Labels, ","))
	}
	path, err := ghRepoPath(owner, repo, "/issues?%s", q.Encode())
	if err != nil {
		return nil, err
	}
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
		if len(r.PullRequest) > 0 && string(r.PullRequest) != "null" {
			continue
		}
		items = append(items, IssueItem{
			Number: r.Number, Title: r.Title, URL: r.HTMLURL, Labels: r.Labels,
			Milestone: r.Milestone, State: strings.ToUpper(strings.TrimSpace(r.State)), UpdatedAt: r.UpdatedAt,
		})
	}
	return items, nil
}

// DoJSON executes a GitHub REST JSON request using c.
func (c *GHClient) DoJSON(ctx context.Context, method, path string, reqBody, out any) error {
	return c.doJSON(ctx, method, path, reqBody, out)
}

func (c *GHClient) doRaw(ctx context.Context, method, path string, reqBody any, extraHeaders map[string]string) (*http.Response, []byte, error) {
	if c == nil {
		return nil, nil, errors.New("GHClient is nil")
	}
	if c.tokens == nil {
		return nil, nil, errors.New("GHClient has no TokenProvider")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tok, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("acquire GitHub token: %w", err)
	}
	var bodyReader io.Reader
	if reqBody != nil {
		encoded, err := json.Marshal(reqBody)
		if err != nil {
			return nil, nil, fmt.Errorf("marshal GitHub request: %w", err)
		}
		bodyReader = bytes.NewReader(encoded)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, nil, fmt.Errorf("build GitHub HTTP request: %w", err)
	}
	setGHHeaders(httpReq, tok, reqBody != nil)
	httpReq.Header.Set("User-Agent", ghClientUserAgent)
	for k, v := range extraHeaders {
		httpReq.Header.Set(k, v)
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, nil, fmt.Errorf("GitHub API %s %s: %w", method, stripQuery(path), err)
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, ghClientMaxRespBytes))
	if err != nil {
		return nil, nil, fmt.Errorf("read GitHub API response (%s %s): %w", method, stripQuery(path), err)
	}
	return resp, respBytes, nil
}

func (c *GHClient) doJSON(ctx context.Context, method, path string, reqBody, out any) error {
	if c == nil {
		return errors.New("GHClient is nil")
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
			return newGHRateLimitError(rlState, rlState.Reason)
		}
		if hasCached && !IsGHForceRefresh(ctx) && cache.IsFresh(cachedEntry, now) {
			return decodeGHJSON(method, path, cachedEntry.Body, out)
		}
	}

	var extraHeaders map[string]string
	if isGET && hasCached && strings.TrimSpace(cachedEntry.ETag) != "" {
		extraHeaders = map[string]string{"If-None-Match": cachedEntry.ETag}
	}
	resp, respBytes, err := c.doRaw(ctx, method, path, reqBody, extraHeaders)
	if err != nil {
		return err
	}

	var rlState GHRateLimitState
	if cache != nil {
		var isHTTPBlocked bool
		if rlState, isHTTPBlocked, _ = cache.UpdateRateLimitFromResponse(c.baseURL, resp, respBytes, now); isHTTPBlocked {
			if isGET && hasCached {
				return decodeGHJSON(method, path, cachedEntry.Body, out)
			}
			return newGHRateLimitError(rlState, extractGHAPIErrorMessage(respBytes))
		}
	}

	if isGET && hasCached && resp.StatusCode == http.StatusNotModified {
		cachedEntry.FetchedAt = now
		if rlState.UpdatedAt.Equal(now) {
			cachedEntry.Remaining, cachedEntry.ResetAt = rlState.Remaining, rlState.ResetAt
		}
		if cache != nil {
			_ = cache.PutEntry(endpoint, cachedEntry)
		}
		return decodeGHJSON(method, path, cachedEntry.Body, out)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return formatGHHTTPError(method, path, resp.StatusCode, respBytes)
	}
	if isGET && cache != nil {
		_ = cache.PutEntry(endpoint, GHCacheEntry{
			URL: endpoint, ETag: strings.TrimSpace(resp.Header.Get("ETag")),
			Body: respBytes, FetchedAt: now, StatusCode: resp.StatusCode,
			Remaining: rlState.Remaining, ResetAt: rlState.ResetAt,
		})
	}
	return decodeGHJSON(method, path, respBytes, out)
}

func formatGHHTTPError(method, path string, statusCode int, respBytes []byte) error {
	if msg := extractGHAPIErrorMessage(respBytes); msg != "" {
		return fmt.Errorf("GitHub API %s %s failed with HTTP %d: %s", method, stripQuery(path), statusCode, msg)
	}
	return fmt.Errorf("GitHub API %s %s failed with HTTP %d", method, stripQuery(path), statusCode)
}

func setGHHeaders(req *http.Request, bearer string, hasBody bool) {
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", ghClientAcceptHeader)
	req.Header.Set("X-GitHub-Api-Version", ghClientAPIVersion)
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
}

func newGHRateLimitError(st GHRateLimitState, msg string) *GHRateLimitError {
	return &GHRateLimitError{ResetAt: st.ResetAt, Remaining: st.Remaining, Limit: st.Limit, RetryAfter: st.RetryAfter, Message: msg}
}

func decodeGHJSON(method, path string, raw []byte, out any) error {
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode GitHub API response (%s %s): %w", method, stripQuery(path), err)
		}
	}
	return nil
}

// ValidateOwnerRepo validates that owner and repo are non-empty GitHub slug segments.
func ValidateOwnerRepo(owner, repo string) error { return validateOwnerRepo(owner, repo) }

func validateOwnerRepo(owner, repo string) error {
	if strings.TrimSpace(owner) == "" || strings.TrimSpace(repo) == "" {
		return errors.New("owner and repo are required")
	}
	return nil
}

func validateRepoNumber(owner, repo string, number int, label string) error {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return err
	}
	if number <= 0 {
		return fmt.Errorf("invalid %s number %d", label, number)
	}
	return nil
}

func validateRepoNumberPath(owner, repo string, number int, label, suffix string, args ...any) (string, error) {
	if err := validateRepoNumber(owner, repo, number, label); err != nil {
		return "", err
	}
	return ghRepoPath(owner, repo, suffix, args...)
}

func stripQuery(path string) string {
	before, _, _ := strings.Cut(path, "?")
	return before
}

func truncateGHMsg(s string) string {
	if msg := strings.TrimSpace(s); len(msg) > ghClientMaxErrMsgBytes {
		return msg[:ghClientMaxErrMsgBytes] + "..."
	} else {
		return msg
	}
}

func extractGHAPIErrorMessage(body []byte) string {
	var errObj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &errObj) == nil && strings.TrimSpace(errObj.Message) != "" {
		return truncateGHMsg(errObj.Message)
	}
	return truncateGHMsg(string(body))
}

// DetectRepos resolves repos from args -> BSQ_REPOS (fallback AGY_REPOS) -> `gh repo view`.
func DetectRepos(args []string) []string {
	if len(args) > 0 {
		return args
	}
	for _, key := range []string{"BSQ_REPOS", "AGY_REPOS"} {
		if env := bsq.LookupEnv(nil, key); env != "" {
			return strings.Fields(env)
		}
	}
	if out, err := RunGHOutput(context.Background(), GHExecOptions{}, "repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner"); err == nil {
		if r := strings.TrimSpace(string(out)); r != "" {
			return []string{r}
		}
	}
	if owner, repo, err := bsq.ResolveGitHubRepo(""); err == nil {
		return []string{owner + "/" + repo}
	}
	return nil
}

// BestLabelRank finds the lowest-rank matching label in labels using ranks and canonical maps.
func BestLabelRank(labels []IssueLabel, ranks map[string]int, canonical map[string]string, normalize func(string) string) (int, string) {
	bestRank, bestLabel := len(ranks), ""
	for _, l := range labels {
		key := normalize(strings.TrimSpace(l.Name))
		if r, ok := ranks[key]; ok && r < bestRank {
			bestRank, bestLabel = r, canonical[key]
			if r == 0 {
				return 0, bestLabel
			}
		}
	}
	return bestRank, bestLabel
}

var (
	priorityRanks = map[string]int{"P0": 0, "P1": 1, "P2": 2}
	priorityCanon = map[string]string{"P0": "P0", "P1": "P1", "P2": "P2"}
)

// IssuePriorityRank returns the priority sort rank (0=P0, 1=P1, 2=P2, 3=unlabelled) and canonical label.
func IssuePriorityRank(item IssueItem) (int, string) {
	return BestLabelRank(item.Labels, priorityRanks, priorityCanon, strings.ToUpper)
}
