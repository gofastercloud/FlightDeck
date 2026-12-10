package bsq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultSummaryLimit is the default number of items shown in Shipped and Up Next.
	DefaultSummaryLimit = 3

	summaryModeSingleRepo = "single-repo"
	summaryModeProject    = "project"
)

// SummaryOptions configures CollectSummary.
type SummaryOptions struct {
	Limit   int
	Project string
	Repo    string
	Workdir string
	JSON    bool
}

// SummaryShippedItem represents a merged PR, closed issue, or release in the Shipped section.
type SummaryShippedItem struct {
	Kind      string    `json:"kind"`
	Repo      string    `json:"repo"`
	Number    int       `json:"number,omitempty"`
	Tag       string    `json:"tag,omitempty"`
	Title     string    `json:"title"`
	URL       string    `json:"url,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// SummaryInFlightIssue represents an active/dispatched issue in the In Flight section.
type SummaryInFlightIssue struct {
	Repo      string   `json:"repo"`
	Number    int      `json:"number"`
	Title     string   `json:"title"`
	URL       string   `json:"url,omitempty"`
	Labels    []string `json:"labels,omitempty"`
	Milestone string   `json:"milestone,omitempty"`
}

// SummaryInFlightPR represents an open pull request in the In Flight section.
type SummaryInFlightPR struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	URL     string `json:"url,omitempty"`
	Draft   bool   `json:"draft,omitempty"`
	HeadRef string `json:"head_ref,omitempty"`
}

// SummarySession represents an active local or fleet Rex session.
type SummarySession struct {
	Session string `json:"session"`
	Host    string `json:"host"`
	Role    string `json:"role"`
	State   string `json:"state"`
	Workers int    `json:"workers"`
	Project string `json:"project,omitempty"`
}

// SummaryInFlight groups active issues, open PRs, and active sessions.
type SummaryInFlight struct {
	Issues   []SummaryInFlightIssue `json:"issues"`
	PRs      []SummaryInFlightPR    `json:"prs"`
	Sessions []SummarySession       `json:"sessions"`
}

// SummaryUpNextItem represents a prioritised backlog or blocked issue.
type SummaryUpNextItem struct {
	Repo            string   `json:"repo"`
	Number          int      `json:"number"`
	Title           string   `json:"title"`
	URL             string   `json:"url,omitempty"`
	Priority        string   `json:"priority,omitempty"`
	Milestone       string   `json:"milestone,omitempty"`
	MilestoneNumber int      `json:"-"`
	Ready           bool     `json:"ready,omitempty"`
	Labels          []string `json:"labels,omitempty"`
}

// SummaryReport is the complete executive summary output for `bsq summary`.
type SummaryReport struct {
	Mode        string               `json:"mode"`
	Project     string               `json:"project,omitempty"`
	Repos       []string             `json:"repos"`
	Limit       int                  `json:"limit"`
	GeneratedAt time.Time            `json:"generated_at"`
	Shipped     []SummaryShippedItem `json:"shipped"`
	InFlight    SummaryInFlight      `json:"in_flight"`
	UpNext      []SummaryUpNextItem  `json:"up_next"`
	Blocked     []SummaryUpNextItem  `json:"blocked,omitempty"`
	Warnings    []string             `json:"warnings,omitempty"`
}

// SummaryIssue is an issue record with optional ClosedAt used by the summary collector.
type SummaryIssue struct {
	Number    int             `json:"number"`
	Title     string          `json:"title"`
	URL       string          `json:"url"`
	Labels    []IssueLabel    `json:"labels"`
	Milestone *IssueMilestone `json:"milestone"`
	State     string          `json:"state"`
	UpdatedAt time.Time       `json:"updatedAt"`
	ClosedAt  time.Time       `json:"closedAt"`
}

// SummaryRelease represents a GitHub release for the Shipped section.
type SummaryRelease struct {
	TagName      string    `json:"tagName"`
	Name         string    `json:"name"`
	URL          string    `json:"url"`
	PublishedAt  time.Time `json:"publishedAt"`
	CreatedAt    time.Time `json:"createdAt"`
	IsDraft      bool      `json:"isDraft"`
	IsPrerelease bool      `json:"isPrerelease"`
}

// SummaryDeps injects external GitHub, fleet, and environment dependencies for testing.
type SummaryDeps struct {
	FetchOpenPRs      func(ctx context.Context, repo string) ([]PRItem, error)
	FetchMergedPRs    func(ctx context.Context, repo string, limit int) ([]PRItem, error)
	FetchOpenIssues   func(ctx context.Context, repo string) ([]SummaryIssue, error)
	FetchClosedIssues func(ctx context.Context, repo string, limit int) ([]SummaryIssue, error)
	FetchReleases     func(ctx context.Context, repo string, limit int) ([]SummaryRelease, error)
	DiscoverFleet     func(opts FleetOptions) FleetReport
	ResolveRepo       func(workdir string) (string, error)
	Getenv            func(string) string
	Now               func() time.Time
}

// CollectSummary gathers shipped items, in-flight work, and up-next/blocked backlog
// across either a single repository or a project fleet.
func CollectSummary(ctx context.Context, opts SummaryOptions, deps SummaryDeps) (SummaryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Limit == 0 {
		opts.Limit = DefaultSummaryLimit
	}
	if opts.Limit < 1 {
		return SummaryReport{}, fmt.Errorf("limit must be >= 1, got %d", opts.Limit)
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		workdir = "."
	}
	getenv := resolveGetenv(deps.Getenv)
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	discoverFleet := deps.DiscoverFleet
	if discoverFleet == nil {
		discoverFleet = DiscoverFleet
	}
	resolveRepo := deps.ResolveRepo
	if resolveRepo == nil {
		resolveRepo = func(wd string) (string, error) {
			owner, repo, err := ResolveGitHubRepo(wd)
			if err != nil {
				return "", err
			}
			return owner + "/" + repo, nil
		}
	}

	project, err := ResolveProject(opts.Project, workdir, getenv)
	if err != nil {
		return SummaryReport{}, err
	}

	report := SummaryReport{
		Mode:        summaryModeSingleRepo,
		Project:     project,
		Repos:       []string{},
		Limit:       opts.Limit,
		GeneratedAt: nowFn().UTC(),
		Shipped:     []SummaryShippedItem{},
		InFlight: SummaryInFlight{
			Issues:   []SummaryInFlightIssue{},
			PRs:      []SummaryInFlightPR{},
			Sessions: []SummarySession{},
		},
		UpNext: []SummaryUpNextItem{},
	}

	var fleetReport FleetReport
	if project != "" {
		report.Mode = summaryModeProject
		fleetReport = discoverFleet(FleetOptions{Project: project})
	} else {
		fleetReport = discoverFleet(FleetOptions{LocalOnly: true})
	}
	appendFleetWarnings(&report, fleetReport)

	repos, err := resolveSummaryRepos(opts, project, workdir, getenv, fleetReport, resolveRepo)
	if err != nil {
		return SummaryReport{}, err
	}
	report.Repos = repos

	if len(repos) == 0 && project != "" {
		report.Warnings = append(report.Warnings, fmt.Sprintf("no repositories discovered for project %q", project))
	}

	report.InFlight.Sessions = collectSummarySessions(project, repos, fleetReport)

	deps = fillDefaultSummaryDeps(deps, workdir, getenv)

	var allShipped []SummaryShippedItem
	var allUpNext []SummaryUpNextItem
	var allBlocked []SummaryUpNextItem

	fetchLimit := opts.Limit * 3
	if fetchLimit < 10 {
		fetchLimit = 10
	}
	if fetchLimit > 100 {
		fetchLimit = 100
	}

	for _, repo := range repos {
		if openPRs, err := deps.FetchOpenPRs(ctx, repo); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("%s open PRs: %v", repo, err))
		} else {
			for _, pr := range openPRs {
				if strings.EqualFold(pr.State, "MERGED") || strings.EqualFold(pr.State, "CLOSED") {
					continue
				}
				report.InFlight.PRs = append(report.InFlight.PRs, SummaryInFlightPR{
					Repo:    repo,
					Number:  pr.Number,
					Title:   pr.Title,
					URL:     pr.URL,
					Draft:   pr.IsDraft,
					HeadRef: pr.HeadRefName,
				})
			}
		}

		if mergedPRs, err := deps.FetchMergedPRs(ctx, repo, fetchLimit); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("%s merged PRs: %v", repo, err))
		} else {
			for _, pr := range mergedPRs {
				if !strings.EqualFold(pr.State, "MERGED") && pr.MergedAt.IsZero() {
					continue
				}
				ts := pr.MergedAt
				if ts.IsZero() {
					ts = pr.UpdatedAt
				}
				allShipped = append(allShipped, SummaryShippedItem{
					Kind:      "pr",
					Repo:      repo,
					Number:    pr.Number,
					Title:     pr.Title,
					URL:       pr.URL,
					Timestamp: ts.UTC(),
				})
			}
		}

		if openIssues, err := deps.FetchOpenIssues(ctx, repo); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("%s open issues: %v", repo, err))
		} else {
			for _, issue := range openIssues {
				labelNames := extractSummaryLabelNames(issue.Labels)
				msTitle, msNum := extractSummaryMilestone(issue.Milestone)

				if hasAnyLabel(labelNames, "dispatched") {
					report.InFlight.Issues = append(report.InFlight.Issues, SummaryInFlightIssue{
						Repo:      repo,
						Number:    issue.Number,
						Title:     issue.Title,
						URL:       issue.URL,
						Labels:    labelNames,
						Milestone: msTitle,
					})
					continue
				}

				_, prio := issuePriorityRank(IssueItem{Labels: issue.Labels})
				item := SummaryUpNextItem{
					Repo:            repo,
					Number:          issue.Number,
					Title:           issue.Title,
					URL:             issue.URL,
					Priority:        prio,
					Milestone:       msTitle,
					MilestoneNumber: msNum,
					Ready:           hasAnyLabel(labelNames, "ready"),
					Labels:          labelNames,
				}
				if hasAnyLabel(labelNames, "blocked", "parked", "on-hold", "wontfix") {
					allBlocked = append(allBlocked, item)
				} else {
					allUpNext = append(allUpNext, item)
				}
			}
		}

		if closedIssues, err := deps.FetchClosedIssues(ctx, repo, fetchLimit); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("%s closed issues: %v", repo, err))
		} else {
			for _, issue := range closedIssues {
				labelNames := extractSummaryLabelNames(issue.Labels)
				if hasAnyLabel(labelNames, "wontfix") {
					continue
				}
				ts := issue.ClosedAt
				if ts.IsZero() {
					ts = issue.UpdatedAt
				}
				allShipped = append(allShipped, SummaryShippedItem{
					Kind:      "issue",
					Repo:      repo,
					Number:    issue.Number,
					Title:     issue.Title,
					URL:       issue.URL,
					Timestamp: ts.UTC(),
				})
			}
		}

		if releases, err := deps.FetchReleases(ctx, repo, fetchLimit); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("%s releases: %v", repo, err))
		} else {
			for _, rel := range releases {
				if rel.IsDraft {
					continue
				}
				ts := rel.PublishedAt
				if ts.IsZero() {
					ts = rel.CreatedAt
				}
				title := strings.TrimSpace(rel.Name)
				if title == "" {
					title = rel.TagName
				}
				relURL := strings.TrimSpace(rel.URL)
				if relURL == "" && rel.TagName != "" {
					relURL = fmt.Sprintf("https://github.com/%s/releases/tag/%s", repo, url.PathEscape(rel.TagName))
				}
				allShipped = append(allShipped, SummaryShippedItem{
					Kind:      "release",
					Repo:      repo,
					Tag:       rel.TagName,
					Title:     title,
					URL:       relURL,
					Timestamp: ts.UTC(),
				})
			}
		}
	}

	sortShippedItems(allShipped)
	if len(allShipped) > opts.Limit {
		allShipped = allShipped[:opts.Limit]
	}
	report.Shipped = allShipped

	sortSummaryInFlight(&report.InFlight)

	sortUpNextItems(allUpNext)
	if len(allUpNext) > opts.Limit {
		allUpNext = allUpNext[:opts.Limit]
	}
	report.UpNext = allUpNext

	sortUpNextItems(allBlocked)
	report.Blocked = allBlocked

	return report, nil
}

func resolveSummaryRepos(
	opts SummaryOptions,
	project string,
	workdir string,
	getenv func(string) string,
	fleetReport FleetReport,
	resolveRepo func(string) (string, error),
) ([]string, error) {
	explicitRepo := strings.TrimSpace(opts.Repo)
	seen := make(map[string]struct{})
	add := func(r string) {
		r = strings.TrimSpace(r)
		if r != "" {
			seen[r] = struct{}{}
		}
	}

	if project != "" {
		if explicitRepo != "" {
			add(explicitRepo)
		}
		if cur, err := resolveRepo(workdir); err == nil {
			add(cur)
		}
		for _, r := range readConfiguredRepos(workdir, getenv) {
			add(r)
		}
		for _, s := range fleetReport.Sessions {
			for _, r := range s.Repos {
				add(r)
			}
		}
		return sortedKeys(seen), nil
	}

	if explicitRepo != "" {
		return []string{explicitRepo}, nil
	}
	if configured := readConfiguredRepos(workdir, getenv); len(configured) > 0 {
		return configured, nil
	}
	cur, err := resolveRepo(workdir)
	if err != nil {
		return nil, fmt.Errorf("resolve repository from %q (pass --repo owner/repo or --project <name>): %w", workdir, err)
	}
	if strings.TrimSpace(cur) == "" {
		return nil, fmt.Errorf("resolve repository from %q (pass --repo owner/repo or --project <name>)", workdir)
	}
	return []string{strings.TrimSpace(cur)}, nil
}

func readConfiguredRepos(workdir string, getenv func(string) string) []string {
	var raw string
	if env := LookupEnvDual(getenv, "FLIGHTDECK_REPOS"); env != "" {
		raw = env
	} else if fileVal := ReadEnvKeyDual(workdir, "FLIGHTDECK_REPOS"); fileVal != "" {
		raw = fileVal
	}
	if raw == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, f := range strings.Fields(raw) {
		if _, ok := seen[f]; !ok {
			seen[f] = struct{}{}
			out = append(out, f)
		}
	}
	return out
}

func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func appendFleetWarnings(report *SummaryReport, fleetReport FleetReport) {
	for _, uh := range fleetReport.UnreachableHosts {
		msg := strings.TrimSpace(uh.Error)
		if msg == "" {
			msg = "unreachable"
		}
		report.Warnings = append(report.Warnings, fmt.Sprintf("rex (%s): %s", uh.Host, msg))
	}
	report.Warnings = append(report.Warnings, fleetReport.Warnings...)
}

func collectSummarySessions(project string, repos []string, fleetReport FleetReport) []SummarySession {
	repoSet := make(map[string]struct{}, len(repos))
	for _, r := range repos {
		repoSet[strings.ToLower(strings.TrimSpace(r))] = struct{}{}
	}
	var out []SummarySession
	for _, s := range fleetReport.Sessions {
		if project == "" && len(repoSet) > 0 && len(s.Repos) > 0 {
			matched := false
			for _, sr := range s.Repos {
				if _, ok := repoSet[strings.ToLower(strings.TrimSpace(sr))]; ok {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, SummarySession{
			Session: s.Session,
			Host:    s.Host,
			Role:    s.Role,
			State:   s.State,
			Workers: s.TotalWorkers,
			Project: s.Project,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Session < out[j].Session
	})
	if out == nil {
		return []SummarySession{}
	}
	return out
}

func fillDefaultSummaryDeps(deps SummaryDeps, workdir string, getenv func(string) string) SummaryDeps {
	ghAppClient := func(fullRepo string) (*GHClient, string, string, bool, error) {
		cfg, ok, err := ResolveGHAppConfig(workdir, getenv)
		if err != nil {
			return nil, "", "", false, err
		}
		if !ok {
			return nil, "", "", false, nil
		}
		owner, repo, err := splitOwnerRepo(fullRepo)
		if err != nil {
			return nil, "", "", false, err
		}
		ts := NewGHAppTokenSource(cfg)
		return NewGHClient(cfg.APIBaseURL, ts.For("cos", repo), cfg.HTTPClient), owner, repo, true, nil
	}

	if deps.FetchOpenPRs == nil {
		deps.FetchOpenPRs = func(ctx context.Context, fullRepo string) ([]PRItem, error) {
			if client, owner, repo, ok, err := ghAppClient(fullRepo); err != nil {
				return nil, err
			} else if ok {
				return client.listSummaryPullRequests(ctx, owner, repo, "open", 50)
			}
			return fetchPRList(
				"pr", "list", "-R", fullRepo, "--state", "open", "--limit", "50",
				"--json", "number,title,url,headRefName,isDraft,state,updatedAt",
			)
		}
	}

	if deps.FetchMergedPRs == nil {
		deps.FetchMergedPRs = func(ctx context.Context, fullRepo string, limit int) ([]PRItem, error) {
			if client, owner, repo, ok, err := ghAppClient(fullRepo); err != nil {
				return nil, err
			} else if ok {
				return client.listSummaryPullRequests(ctx, owner, repo, "merged", limit)
			}
			return fetchPRList(
				"pr", "list", "-R", fullRepo, "--state", "merged", "--limit", strconv.Itoa(limit),
				"--json", "number,title,url,headRefName,isDraft,state,updatedAt,mergedAt",
			)
		}
	}

	if deps.FetchOpenIssues == nil {
		deps.FetchOpenIssues = func(ctx context.Context, fullRepo string) ([]SummaryIssue, error) {
			if client, owner, repo, ok, err := ghAppClient(fullRepo); err != nil {
				return nil, err
			} else if ok {
				return client.listSummaryIssues(ctx, owner, repo, "open", 100)
			}
			return fetchSummaryIssueList(
				"issue", "list", "-R", fullRepo, "--state", "open", "--limit", "100",
				"--json", "number,title,url,labels,milestone,state,updatedAt",
			)
		}
	}

	if deps.FetchClosedIssues == nil {
		deps.FetchClosedIssues = func(ctx context.Context, fullRepo string, limit int) ([]SummaryIssue, error) {
			if client, owner, repo, ok, err := ghAppClient(fullRepo); err != nil {
				return nil, err
			} else if ok {
				return client.listSummaryIssues(ctx, owner, repo, "closed", limit)
			}
			return fetchSummaryIssueList(
				"issue", "list", "-R", fullRepo, "--state", "closed", "--limit", strconv.Itoa(limit),
				"--json", "number,title,url,labels,milestone,state,updatedAt,closedAt",
			)
		}
	}

	if deps.FetchReleases == nil {
		deps.FetchReleases = func(ctx context.Context, fullRepo string, limit int) ([]SummaryRelease, error) {
			if client, owner, repo, ok, err := ghAppClient(fullRepo); err != nil {
				return nil, err
			} else if ok {
				return client.listSummaryReleases(ctx, owner, repo, limit)
			}
			return fetchSummaryReleaseList(
				"release", "list", "-R", fullRepo, "--limit", strconv.Itoa(limit),
				"--json", "tagName,name,publishedAt,createdAt,isDraft,isPrerelease",
			)
		}
	}

	return deps
}

func (c *GHClient) listSummaryPullRequests(ctx context.Context, owner, repo, state string, limit int) ([]PRItem, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	wantMerged := strings.EqualFold(strings.TrimSpace(state), "merged")
	apiState := "open"
	if wantMerged {
		apiState = "closed"
	} else if s := strings.ToLower(strings.TrimSpace(state)); s != "" {
		apiState = s
	}

	q := url.Values{}
	q.Set("state", apiState)
	q.Set("sort", "updated")
	q.Set("direction", "desc")
	q.Set("per_page", strconv.Itoa(limit))

	path := fmt.Sprintf("/repos/%s/%s/pulls?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	var raw []struct {
		Number    int        `json:"number"`
		Title     string     `json:"title"`
		HTMLURL   string     `json:"html_url"`
		Draft     bool       `json:"draft"`
		State     string     `json:"state"`
		UpdatedAt time.Time  `json:"updated_at"`
		MergedAt  *time.Time `json:"merged_at"`
		Head      struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}

	items := make([]PRItem, 0, len(raw))
	for _, r := range raw {
		if wantMerged && r.MergedAt == nil {
			continue
		}
		var mergedAt time.Time
		if r.MergedAt != nil {
			mergedAt = *r.MergedAt
		}
		prState := strings.ToUpper(strings.TrimSpace(r.State))
		if r.MergedAt != nil {
			prState = "MERGED"
		}
		items = append(items, PRItem{
			Number:      r.Number,
			Title:       r.Title,
			URL:         r.HTMLURL,
			HeadRefName: r.Head.Ref,
			IsDraft:     r.Draft,
			State:       prState,
			UpdatedAt:   r.UpdatedAt,
			MergedAt:    mergedAt,
		})
	}
	return items, nil
}

func (c *GHClient) listSummaryIssues(ctx context.Context, owner, repo, state string, limit int) ([]SummaryIssue, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	state = strings.ToLower(strings.TrimSpace(state))
	if state == "" {
		state = "open"
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	q := url.Values{}
	q.Set("state", state)
	q.Set("sort", "updated")
	q.Set("direction", "desc")
	q.Set("per_page", strconv.Itoa(limit))

	path := fmt.Sprintf("/repos/%s/%s/issues?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	var raw []struct {
		Number      int             `json:"number"`
		Title       string          `json:"title"`
		HTMLURL     string          `json:"html_url"`
		Labels      []IssueLabel    `json:"labels"`
		Milestone   *IssueMilestone `json:"milestone"`
		State       string          `json:"state"`
		UpdatedAt   time.Time       `json:"updated_at"`
		ClosedAt    *time.Time      `json:"closed_at"`
		PullRequest json.RawMessage `json:"pull_request,omitempty"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}

	items := make([]SummaryIssue, 0, len(raw))
	for _, r := range raw {
		if len(r.PullRequest) > 0 && string(r.PullRequest) != "null" {
			continue
		}
		var closedAt time.Time
		if r.ClosedAt != nil {
			closedAt = *r.ClosedAt
		}
		items = append(items, SummaryIssue{
			Number:    r.Number,
			Title:     r.Title,
			URL:       r.HTMLURL,
			Labels:    r.Labels,
			Milestone: r.Milestone,
			State:     strings.ToUpper(strings.TrimSpace(r.State)),
			UpdatedAt: r.UpdatedAt,
			ClosedAt:  closedAt,
		})
	}
	return items, nil
}

func (c *GHClient) listSummaryReleases(ctx context.Context, owner, repo string, limit int) ([]SummaryRelease, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	q := url.Values{}
	q.Set("per_page", strconv.Itoa(limit))

	path := fmt.Sprintf("/repos/%s/%s/releases?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	var raw []struct {
		TagName     string     `json:"tag_name"`
		Name        string     `json:"name"`
		HTMLURL     string     `json:"html_url"`
		PublishedAt *time.Time `json:"published_at"`
		CreatedAt   time.Time  `json:"created_at"`
		Draft       bool       `json:"draft"`
		Prerelease  bool       `json:"prerelease"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}

	items := make([]SummaryRelease, 0, len(raw))
	for _, r := range raw {
		var pubAt time.Time
		if r.PublishedAt != nil {
			pubAt = *r.PublishedAt
		}
		items = append(items, SummaryRelease{
			TagName:      r.TagName,
			Name:         r.Name,
			URL:          r.HTMLURL,
			PublishedAt:  pubAt,
			CreatedAt:    r.CreatedAt,
			IsDraft:      r.Draft,
			IsPrerelease: r.Prerelease,
		})
	}
	return items, nil
}

func fetchSummaryIssueList(args ...string) ([]SummaryIssue, error) {
	out, err := exec.Command("gh", args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	var items []SummaryIssue
	if len(strings.TrimSpace(string(out))) == 0 {
		return items, nil
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func fetchSummaryReleaseList(args ...string) ([]SummaryRelease, error) {
	out, err := exec.Command("gh", args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	var items []SummaryRelease
	if len(strings.TrimSpace(string(out))) == 0 {
		return items, nil
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func extractSummaryLabelNames(labels []IssueLabel) []string {
	if len(labels) == 0 {
		return nil
	}
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		if name := strings.TrimSpace(l.Name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func extractSummaryMilestone(ms *IssueMilestone) (string, int) {
	if ms == nil {
		return "", 0
	}
	return strings.TrimSpace(ms.Title), ms.Number
}

func hasAnyLabel(labels []string, targets ...string) bool {
	for _, l := range labels {
		norm := strings.ToLower(strings.TrimSpace(l))
		for _, t := range targets {
			if norm == t {
				return true
			}
		}
	}
	return false
}

func sortShippedItems(items []SummaryShippedItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].Timestamp.Equal(items[j].Timestamp) {
			return items[i].Timestamp.After(items[j].Timestamp)
		}
		if items[i].Repo != items[j].Repo {
			return items[i].Repo < items[j].Repo
		}
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		if items[i].Number != items[j].Number {
			return items[i].Number > items[j].Number
		}
		return items[i].Tag < items[j].Tag
	})
}

func sortSummaryInFlight(inFlight *SummaryInFlight) {
	sort.SliceStable(inFlight.Issues, func(i, j int) bool {
		if inFlight.Issues[i].Repo != inFlight.Issues[j].Repo {
			return inFlight.Issues[i].Repo < inFlight.Issues[j].Repo
		}
		return inFlight.Issues[i].Number < inFlight.Issues[j].Number
	})
	sort.SliceStable(inFlight.PRs, func(i, j int) bool {
		if inFlight.PRs[i].Repo != inFlight.PRs[j].Repo {
			return inFlight.PRs[i].Repo < inFlight.PRs[j].Repo
		}
		return inFlight.PRs[i].Number < inFlight.PRs[j].Number
	})
}

func priorityRankString(p string) int {
	switch strings.ToUpper(strings.TrimSpace(p)) {
	case "P0":
		return 0
	case "P1":
		return 1
	case "P2":
		return 2
	default:
		return 3
	}
}

func sortUpNextItems(items []SummaryUpNextItem) {
	sort.SliceStable(items, func(i, j int) bool {
		pi := priorityRankString(items[i].Priority)
		pj := priorityRankString(items[j].Priority)
		if pi != pj {
			return pi < pj
		}

		hasMi := items[i].Milestone != "" || items[i].MilestoneNumber > 0
		hasMj := items[j].Milestone != "" || items[j].MilestoneNumber > 0
		if hasMi != hasMj {
			return hasMi
		}
		if hasMi && hasMj {
			if items[i].MilestoneNumber > 0 && items[j].MilestoneNumber > 0 && items[i].MilestoneNumber != items[j].MilestoneNumber {
				return items[i].MilestoneNumber < items[j].MilestoneNumber
			}
			if items[i].Milestone != items[j].Milestone {
				return items[i].Milestone < items[j].Milestone
			}
		}

		if items[i].Ready != items[j].Ready {
			return items[i].Ready
		}
		if items[i].Number != items[j].Number {
			return items[i].Number < items[j].Number
		}
		return items[i].Repo < items[j].Repo
	})
}

// FormatSummaryText renders a terse, scannable executive summary of report.
func FormatSummaryText(report SummaryReport) string {
	var b strings.Builder

	multiRepo := report.Mode == summaryModeProject || len(report.Repos) > 1
	if report.Mode == summaryModeProject {
		fmt.Fprintf(&b, "Summary: project %s (%d repos)\n", report.Project, len(report.Repos))
	} else if len(report.Repos) == 1 {
		fmt.Fprintf(&b, "Summary: %s (single-repo)\n", report.Repos[0])
	} else {
		fmt.Fprintf(&b, "Summary (%s)\n", report.Mode)
	}

	fmt.Fprintf(&b, "\nShipped (last %d)\n", report.Limit)
	if len(report.Shipped) == 0 {
		b.WriteString("  (none)\n")
	} else {
		for _, item := range report.Shipped {
			ref := item.Tag
			if item.Kind != "release" {
				if multiRepo && item.Repo != "" {
					ref = fmt.Sprintf("%s#%d", shortRepoName(item.Repo), item.Number)
				} else {
					ref = fmt.Sprintf("#%d", item.Number)
				}
			}
			dateStr := ""
			if !item.Timestamp.IsZero() {
				dateStr = item.Timestamp.UTC().Format("2006-01-02")
			}
			var meta []string
			if multiRepo && item.Repo != "" {
				meta = append(meta, item.Repo)
			}
			if dateStr != "" {
				meta = append(meta, dateStr)
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, "  - [%s] %s %s (%s)\n", item.Kind, ref, item.Title, strings.Join(meta, ", "))
			} else {
				fmt.Fprintf(&b, "  - [%s] %s %s\n", item.Kind, ref, item.Title)
			}
		}
	}

	b.WriteString("\nIn Flight\n")
	if len(report.InFlight.Issues) == 0 && len(report.InFlight.PRs) == 0 && len(report.InFlight.Sessions) == 0 {
		b.WriteString("  (none)\n")
	} else {
		for _, issue := range report.InFlight.Issues {
			ref := fmt.Sprintf("#%d", issue.Number)
			if multiRepo && issue.Repo != "" {
				ref = fmt.Sprintf("%s#%d", shortRepoName(issue.Repo), issue.Number)
			}
			var tags []string
			if multiRepo && issue.Repo != "" {
				tags = append(tags, issue.Repo)
			}
			if issue.Milestone != "" {
				tags = append(tags, issue.Milestone)
			}
			if len(tags) > 0 {
				fmt.Fprintf(&b, "  - [issue] %s %s (%s)\n", ref, issue.Title, strings.Join(tags, ", "))
			} else {
				fmt.Fprintf(&b, "  - [issue] %s %s\n", ref, issue.Title)
			}
		}
		for _, pr := range report.InFlight.PRs {
			ref := fmt.Sprintf("#%d", pr.Number)
			if multiRepo && pr.Repo != "" {
				ref = fmt.Sprintf("%s#%d", shortRepoName(pr.Repo), pr.Number)
			}
			var meta []string
			if multiRepo && pr.Repo != "" {
				meta = append(meta, pr.Repo)
			}
			if pr.HeadRef != "" {
				meta = append(meta, pr.HeadRef)
			}
			if pr.Draft {
				meta = append(meta, "draft")
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, "  - [pr] %s %s (%s)\n", ref, pr.Title, strings.Join(meta, ", "))
			} else {
				fmt.Fprintf(&b, "  - [pr] %s %s\n", ref, pr.Title)
			}
		}
		for _, sess := range report.InFlight.Sessions {
			fmt.Fprintf(&b, "  - [session] %s (%s, %s, %s, %d workers)\n",
				sess.Session, sess.Host, sess.Role, sess.State, sess.Workers)
		}
	}

	fmt.Fprintf(&b, "\nUp Next (next %d)\n", report.Limit)
	if len(report.UpNext) == 0 {
		b.WriteString("  (none)\n")
	} else {
		for _, item := range report.UpNext {
			ref := fmt.Sprintf("#%d", item.Number)
			if multiRepo && item.Repo != "" {
				ref = fmt.Sprintf("%s#%d", shortRepoName(item.Repo), item.Number)
			}
			prio := item.Priority
			if prio == "" {
				prio = "-"
			}
			var meta []string
			if multiRepo && item.Repo != "" {
				meta = append(meta, item.Repo)
			}
			if item.Milestone != "" {
				meta = append(meta, item.Milestone)
			}
			if item.Ready {
				meta = append(meta, "ready")
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, "  - [%s] %s %s (%s)\n", prio, ref, item.Title, strings.Join(meta, ", "))
			} else {
				fmt.Fprintf(&b, "  - [%s] %s %s\n", prio, ref, item.Title)
			}
		}
	}

	if len(report.Blocked) > 0 {
		fmt.Fprintf(&b, "\nBlocked (%d)\n", len(report.Blocked))
		for _, item := range report.Blocked {
			ref := fmt.Sprintf("#%d", item.Number)
			if multiRepo && item.Repo != "" {
				ref = fmt.Sprintf("%s#%d", shortRepoName(item.Repo), item.Number)
			}
			prio := item.Priority
			if prio == "" {
				prio = "-"
			}
			var meta []string
			if multiRepo && item.Repo != "" {
				meta = append(meta, item.Repo)
			}
			if len(item.Labels) > 0 {
				meta = append(meta, strings.Join(item.Labels, ", "))
			}
			if len(meta) > 0 {
				fmt.Fprintf(&b, "  - [%s] %s %s (%s)\n", prio, ref, item.Title, strings.Join(meta, "; "))
			} else {
				fmt.Fprintf(&b, "  - [%s] %s %s\n", prio, ref, item.Title)
			}
		}
	}

	if len(report.Warnings) > 0 {
		fmt.Fprintf(&b, "\nWarnings (%d)\n", len(report.Warnings))
		for _, w := range report.Warnings {
			fmt.Fprintf(&b, "  - %s\n", w)
		}
	}

	return b.String()
}
