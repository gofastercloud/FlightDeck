package bsq

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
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
			o, r, err := ResolveGitHubRepo(wd)
			if err != nil {
				return "", err
			}
			return o + "/" + r, nil
		}
	}

	project, err := ResolveProject(opts.Project, workdir, getenv)
	if err != nil {
		return SummaryReport{}, err
	}

	report := SummaryReport{
		Mode: summaryModeSingleRepo, Project: project, Repos: []string{}, Limit: opts.Limit, GeneratedAt: nowFn().UTC(),
		Shipped: []SummaryShippedItem{}, UpNext: []SummaryUpNextItem{},
		InFlight: SummaryInFlight{Issues: []SummaryInFlightIssue{}, PRs: []SummaryInFlightPR{}, Sessions: []SummarySession{}},
	}

	fleetOpts := FleetOptions{LocalOnly: true}
	if project != "" {
		report.Mode = summaryModeProject
		fleetOpts = FleetOptions{Project: project}
	}
	fleetReport := discoverFleet(fleetOpts)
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
	var allUpNext, allBlocked []SummaryUpNextItem
	fetchLimit := min(max(opts.Limit*3, 10), 100)

	for _, repo := range repos {
		collectRepoSummary(ctx, repo, fetchLimit, deps, &report, &allShipped, &allUpNext, &allBlocked)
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

func collectRepoSummary(
	ctx context.Context, repo string, fetchLimit int, deps SummaryDeps, report *SummaryReport,
	allShipped *[]SummaryShippedItem, allUpNext, allBlocked *[]SummaryUpNextItem,
) {
	if openPRs, err := deps.FetchOpenPRs(ctx, repo); err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("%s open PRs: %v", repo, err))
	} else {
		for _, pr := range openPRs {
			if strings.EqualFold(pr.State, "MERGED") || strings.EqualFold(pr.State, "CLOSED") {
				continue
			}
			report.InFlight.PRs = append(report.InFlight.PRs, SummaryInFlightPR{
				Repo: repo, Number: pr.Number, Title: pr.Title, URL: pr.URL, Draft: pr.IsDraft, HeadRef: pr.HeadRefName,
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
			*allShipped = append(*allShipped, SummaryShippedItem{
				Kind: "pr", Repo: repo, Number: pr.Number, Title: pr.Title, URL: pr.URL,
				Timestamp: firstNonZeroTime(pr.MergedAt, pr.UpdatedAt).UTC(),
			})
		}
	}
	if openIssues, err := deps.FetchOpenIssues(ctx, repo); err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("%s open issues: %v", repo, err))
	} else {
		for _, issue := range openIssues {
			labelNames := extractSummaryLabelNames(issue.Labels)
			var msTitle string
			var msNum int
			if issue.Milestone != nil {
				msTitle, msNum = strings.TrimSpace(issue.Milestone.Title), issue.Milestone.Number
			}
			if hasAnyLabel(labelNames, "dispatched") {
				report.InFlight.Issues = append(report.InFlight.Issues, SummaryInFlightIssue{
					Repo: repo, Number: issue.Number, Title: issue.Title, URL: issue.URL, Labels: labelNames, Milestone: msTitle,
				})
				continue
			}
			_, prio := issuePriorityRank(IssueItem{Labels: issue.Labels})
			item := SummaryUpNextItem{
				Repo: repo, Number: issue.Number, Title: issue.Title, URL: issue.URL,
				Priority: prio, Milestone: msTitle, MilestoneNumber: msNum,
				Ready: hasAnyLabel(labelNames, "ready"), Labels: labelNames,
			}
			if hasAnyLabel(labelNames, "blocked", "parked", "on-hold", "wontfix") {
				*allBlocked = append(*allBlocked, item)
			} else {
				*allUpNext = append(*allUpNext, item)
			}
		}
	}
	if closedIssues, err := deps.FetchClosedIssues(ctx, repo, fetchLimit); err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("%s closed issues: %v", repo, err))
	} else {
		for _, issue := range closedIssues {
			if hasAnyLabel(extractSummaryLabelNames(issue.Labels), "wontfix") {
				continue
			}
			*allShipped = append(*allShipped, SummaryShippedItem{
				Kind: "issue", Repo: repo, Number: issue.Number, Title: issue.Title, URL: issue.URL,
				Timestamp: firstNonZeroTime(issue.ClosedAt, issue.UpdatedAt).UTC(),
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
			title := cmp.Or(strings.TrimSpace(rel.Name), rel.TagName)
			relURL := strings.TrimSpace(rel.URL)
			if relURL == "" && rel.TagName != "" {
				relURL = fmt.Sprintf("https://github.com/%s/releases/tag/%s", repo, url.PathEscape(rel.TagName))
			}
			*allShipped = append(*allShipped, SummaryShippedItem{
				Kind: "release", Repo: repo, Tag: rel.TagName, Title: title, URL: relURL,
				Timestamp: firstNonZeroTime(rel.PublishedAt, rel.CreatedAt).UTC(),
			})
		}
	}
}

func firstNonZeroTime(primary, fallback time.Time) time.Time {
	if !primary.IsZero() {
		return primary
	}
	return fallback
}

func resolveSummaryRepos(
	opts SummaryOptions,
	project, workdir string,
	getenv func(string) string,
	fleetReport FleetReport,
	resolveRepo func(string) (string, error),
) ([]string, error) {
	explicitRepo := strings.TrimSpace(opts.Repo)
	if project != "" {
		seen := make(map[string]struct{})
		add := func(r string) {
			if r = strings.TrimSpace(r); r != "" {
				seen[r] = struct{}{}
			}
		}
		add(explicitRepo)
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
		if len(seen) == 0 {
			return []string{}, nil
		}
		return slices.Sorted(maps.Keys(seen)), nil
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
	raw := cmp.Or(LookupEnv(getenv, "BSQ_REPOS"), ReadRepoEnvKey(workdir, "BSQ_REPOS"))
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

func appendFleetWarnings(report *SummaryReport, fleetReport FleetReport) {
	for _, uh := range fleetReport.UnreachableHosts {
		report.Warnings = append(report.Warnings, fmt.Sprintf("rex (%s): %s", uh.Host, cmp.Or(strings.TrimSpace(uh.Error), "unreachable")))
	}
	report.Warnings = append(report.Warnings, fleetReport.Warnings...)
}

func collectSummarySessions(project string, repos []string, fleetReport FleetReport) []SummarySession {
	repoSet := make(map[string]struct{}, len(repos))
	for _, r := range repos {
		repoSet[strings.ToLower(strings.TrimSpace(r))] = struct{}{}
	}
	out := []SummarySession{}
	for _, s := range fleetReport.Sessions {
		if project == "" && len(repoSet) > 0 && len(s.Repos) > 0 {
			if !slices.ContainsFunc(s.Repos, func(sr string) bool {
				_, ok := repoSet[strings.ToLower(strings.TrimSpace(sr))]
				return ok
			}) {
				continue
			}
		}
		out = append(out, SummarySession{
			Session: s.Session, Host: s.Host, Role: s.Role, State: s.State, Workers: s.TotalWorkers, Project: s.Project,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Session < out[j].Session
	})
	return out
}

func summaryFetch[T any](
	workdir string,
	getenv func(string) string,
	fullRepo string,
	rest func(*GHClient, string, string) ([]T, error),
	cliArgs ...string,
) ([]T, error) {
	if cfg, ok, err := ResolveGHAppConfig(workdir, getenv); err != nil {
		return nil, err
	} else if ok {
		owner, repo, err := splitOwnerRepo(fullRepo)
		if err != nil {
			return nil, err
		}
		client := NewGHClient(cfg.APIBaseURL, NewGHAppTokenSource(cfg).For("cos", repo), cfg.HTTPClient)
		return rest(client, owner, repo)
	}
	return fetchSummaryGHJSON[T](cliArgs...)
}

func fillDefaultSummaryDeps(deps SummaryDeps, workdir string, getenv func(string) string) SummaryDeps {
	prFetcher := func(ctx context.Context, fullRepo, state string, limit int, fields string) ([]PRItem, error) {
		return summaryFetch(workdir, getenv, fullRepo, func(c *GHClient, o, r string) ([]PRItem, error) {
			return c.listSummaryPullRequests(ctx, o, r, state, limit)
		}, "pr", "list", "-R", fullRepo, "--state", state, "--limit", strconv.Itoa(limit), "--json", fields)
	}
	issueFetcher := func(ctx context.Context, fullRepo, state string, limit int, fields string) ([]SummaryIssue, error) {
		return summaryFetch(workdir, getenv, fullRepo, func(c *GHClient, o, r string) ([]SummaryIssue, error) {
			return c.listSummaryIssues(ctx, o, r, state, limit)
		}, "issue", "list", "-R", fullRepo, "--state", state, "--limit", strconv.Itoa(limit), "--json", fields)
	}
	if deps.FetchOpenPRs == nil {
		deps.FetchOpenPRs = func(ctx context.Context, fullRepo string) ([]PRItem, error) {
			return prFetcher(ctx, fullRepo, "open", 50, "number,title,url,headRefName,isDraft,state,updatedAt")
		}
	}
	if deps.FetchMergedPRs == nil {
		deps.FetchMergedPRs = func(ctx context.Context, fullRepo string, limit int) ([]PRItem, error) {
			return prFetcher(ctx, fullRepo, "merged", limit, "number,title,url,headRefName,isDraft,state,updatedAt,mergedAt")
		}
	}
	if deps.FetchOpenIssues == nil {
		deps.FetchOpenIssues = func(ctx context.Context, fullRepo string) ([]SummaryIssue, error) {
			return issueFetcher(ctx, fullRepo, "open", 100, "number,title,url,labels,milestone,state,updatedAt")
		}
	}
	if deps.FetchClosedIssues == nil {
		deps.FetchClosedIssues = func(ctx context.Context, fullRepo string, limit int) ([]SummaryIssue, error) {
			return issueFetcher(ctx, fullRepo, "closed", limit, "number,title,url,labels,milestone,state,updatedAt,closedAt")
		}
	}
	if deps.FetchReleases == nil {
		deps.FetchReleases = func(ctx context.Context, fullRepo string, limit int) ([]SummaryRelease, error) {
			return summaryFetch(workdir, getenv, fullRepo, func(c *GHClient, o, r string) ([]SummaryRelease, error) {
				return c.listSummaryReleases(ctx, o, r, limit)
			}, "release", "list", "-R", fullRepo, "--limit", strconv.Itoa(limit), "--json", "tagName,name,publishedAt,createdAt,isDraft,isPrerelease")
		}
	}
	return deps
}

func fetchSummaryREST[Raw any, Out any](
	ctx context.Context,
	c *GHClient,
	owner, repo, resource string,
	q url.Values,
	limit, defaultLimit int,
	convert func(Raw) (Out, bool),
) ([]Out, error) {
	if err := validateOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = defaultLimit
	}
	q.Set("per_page", strconv.Itoa(limit))
	path := fmt.Sprintf("/repos/%s/%s/%s?%s", url.PathEscape(owner), url.PathEscape(repo), resource, q.Encode())
	var raw []Raw
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	items := make([]Out, 0, len(raw))
	for _, r := range raw {
		if out, ok := convert(r); ok {
			items = append(items, out)
		}
	}
	return items, nil
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func (c *GHClient) listSummaryPullRequests(ctx context.Context, owner, repo, state string, limit int) ([]PRItem, error) {
	wantMerged := strings.EqualFold(strings.TrimSpace(state), "merged")
	apiState := "open"
	if wantMerged {
		apiState = "closed"
	} else if s := strings.ToLower(strings.TrimSpace(state)); s != "" {
		apiState = s
	}
	q := url.Values{"state": {apiState}, "sort": {"updated"}, "direction": {"desc"}}
	type rawPR struct {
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
	return fetchSummaryREST(ctx, c, owner, repo, "pulls", q, limit, 30, func(r rawPR) (PRItem, bool) {
		if wantMerged && r.MergedAt == nil {
			return PRItem{}, false
		}
		prState := strings.ToUpper(strings.TrimSpace(r.State))
		if r.MergedAt != nil {
			prState = "MERGED"
		}
		return PRItem{
			Number: r.Number, Title: r.Title, URL: r.HTMLURL, HeadRefName: r.Head.Ref,
			IsDraft: r.Draft, State: prState, UpdatedAt: r.UpdatedAt, MergedAt: derefTime(r.MergedAt),
		}, true
	})
}

func (c *GHClient) listSummaryIssues(ctx context.Context, owner, repo, state string, limit int) ([]SummaryIssue, error) {
	if state = strings.ToLower(strings.TrimSpace(state)); state == "" {
		state = "open"
	}
	q := url.Values{"state": {state}, "sort": {"updated"}, "direction": {"desc"}}
	type rawIssue struct {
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
	return fetchSummaryREST(ctx, c, owner, repo, "issues", q, limit, 50, func(r rawIssue) (SummaryIssue, bool) {
		if len(r.PullRequest) > 0 && string(r.PullRequest) != "null" {
			return SummaryIssue{}, false
		}
		return SummaryIssue{
			Number: r.Number, Title: r.Title, URL: r.HTMLURL, Labels: r.Labels, Milestone: r.Milestone,
			State: strings.ToUpper(strings.TrimSpace(r.State)), UpdatedAt: r.UpdatedAt, ClosedAt: derefTime(r.ClosedAt),
		}, true
	})
}

func (c *GHClient) listSummaryReleases(ctx context.Context, owner, repo string, limit int) ([]SummaryRelease, error) {
	type rawRelease struct {
		TagName     string     `json:"tag_name"`
		Name        string     `json:"name"`
		HTMLURL     string     `json:"html_url"`
		PublishedAt *time.Time `json:"published_at"`
		CreatedAt   time.Time  `json:"created_at"`
		Draft       bool       `json:"draft"`
		Prerelease  bool       `json:"prerelease"`
	}
	return fetchSummaryREST(ctx, c, owner, repo, "releases", url.Values{}, limit, 30, func(r rawRelease) (SummaryRelease, bool) {
		return SummaryRelease{
			TagName: r.TagName, Name: r.Name, URL: r.HTMLURL,
			PublishedAt: derefTime(r.PublishedAt), CreatedAt: r.CreatedAt,
			IsDraft: r.Draft, IsPrerelease: r.Prerelease,
		}, true
	})
}

func fetchSummaryGHJSON[T any](args ...string) ([]T, error) {
	out, err := RunGHOutput(context.Background(), GHExecOptions{}, args...)
	if err != nil || len(strings.TrimSpace(string(out))) == 0 {
		return nil, err
	}
	var items []T
	return items, json.Unmarshal(out, &items)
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

func hasAnyLabel(labels []string, targets ...string) bool {
	for _, l := range labels {
		if slices.Contains(targets, strings.ToLower(strings.TrimSpace(l))) {
			return true
		}
	}
	return false
}

func sortShippedItems(items []SummaryShippedItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if !a.Timestamp.Equal(b.Timestamp) {
			return a.Timestamp.After(b.Timestamp)
		}
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.Kind, b.Kind), cmp.Compare(b.Number, a.Number), cmp.Compare(a.Tag, b.Tag)) < 0
	})
}

func sortSummaryInFlight(inFlight *SummaryInFlight) {
	sort.SliceStable(inFlight.Issues, func(i, j int) bool {
		return cmp.Or(cmp.Compare(inFlight.Issues[i].Repo, inFlight.Issues[j].Repo), cmp.Compare(inFlight.Issues[i].Number, inFlight.Issues[j].Number)) < 0
	})
	sort.SliceStable(inFlight.PRs, func(i, j int) bool {
		return cmp.Or(cmp.Compare(inFlight.PRs[i].Repo, inFlight.PRs[j].Repo), cmp.Compare(inFlight.PRs[i].Number, inFlight.PRs[j].Number)) < 0
	})
}

func priorityRankString(p string) int {
	if idx := slices.Index([]string{"P0", "P1", "P2"}, strings.ToUpper(strings.TrimSpace(p))); idx >= 0 {
		return idx
	}
	return 3
}

func sortUpNextItems(items []SummaryUpNextItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if pi, pj := priorityRankString(a.Priority), priorityRankString(b.Priority); pi != pj {
			return pi < pj
		}
		hasMi := a.Milestone != "" || a.MilestoneNumber > 0
		hasMj := b.Milestone != "" || b.MilestoneNumber > 0
		if hasMi != hasMj {
			return hasMi
		}
		if hasMi && a.MilestoneNumber > 0 && b.MilestoneNumber > 0 && a.MilestoneNumber != b.MilestoneNumber {
			return a.MilestoneNumber < b.MilestoneNumber
		}
		if hasMi && a.Milestone != b.Milestone {
			return a.Milestone < b.Milestone
		}
		if a.Ready != b.Ready {
			return a.Ready
		}
		return cmp.Or(cmp.Compare(a.Number, b.Number), cmp.Compare(a.Repo, b.Repo)) < 0
	})
}

func formatSummaryRef(multiRepo bool, repo string, number int) string {
	if multiRepo && repo != "" {
		return fmt.Sprintf("%s#%d", shortRepoName(repo), number)
	}
	return fmt.Sprintf("#%d", number)
}

func appendSummaryItemLine(b *strings.Builder, badge, ref, title string, multiRepo bool, repo, sep string, extra ...string) {
	var meta []string
	if multiRepo && repo != "" {
		meta = append(meta, repo)
	}
	for _, s := range extra {
		if s != "" {
			meta = append(meta, s)
		}
	}
	if len(meta) > 0 {
		fmt.Fprintf(b, "  - [%s] %s %s (%s)\n", badge, ref, title, strings.Join(meta, sep))
	} else {
		fmt.Fprintf(b, "  - [%s] %s %s\n", badge, ref, title)
	}
}

func whenStr(cond bool, s string) string {
	if cond {
		return s
	}
	return ""
}

func FormatSummaryText(report SummaryReport) string {
	var b strings.Builder
	multiRepo := report.Mode == summaryModeProject || len(report.Repos) > 1
	switch {
	case report.Mode == summaryModeProject:
		fmt.Fprintf(&b, "Summary: project %s (%d repos)\n", report.Project, len(report.Repos))
	case len(report.Repos) == 1:
		fmt.Fprintf(&b, "Summary: %s (single-repo)\n", report.Repos[0])
	default:
		fmt.Fprintf(&b, "Summary (%s)\n", report.Mode)
	}

	fmt.Fprintf(&b, "\nShipped (last %d)\n", report.Limit)
	if len(report.Shipped) == 0 {
		b.WriteString("  (none)\n")
	}
	for _, item := range report.Shipped {
		ref := item.Tag
		if item.Kind != "release" {
			ref = formatSummaryRef(multiRepo, item.Repo, item.Number)
		}
		appendSummaryItemLine(&b, item.Kind, ref, item.Title, multiRepo, item.Repo, ", ", whenStr(!item.Timestamp.IsZero(), item.Timestamp.UTC().Format("2006-01-02")))
	}

	b.WriteString("\nIn Flight\n")
	if len(report.InFlight.Issues) == 0 && len(report.InFlight.PRs) == 0 && len(report.InFlight.Sessions) == 0 {
		b.WriteString("  (none)\n")
	}
	for _, issue := range report.InFlight.Issues {
		appendSummaryItemLine(&b, "issue", formatSummaryRef(multiRepo, issue.Repo, issue.Number), issue.Title, multiRepo, issue.Repo, ", ", issue.Milestone)
	}
	for _, pr := range report.InFlight.PRs {
		appendSummaryItemLine(&b, "pr", formatSummaryRef(multiRepo, pr.Repo, pr.Number), pr.Title, multiRepo, pr.Repo, ", ", pr.HeadRef, whenStr(pr.Draft, "draft"))
	}
	for _, sess := range report.InFlight.Sessions {
		fmt.Fprintf(&b, "  - [session] %s (%s, %s, %s, %d workers)\n", sess.Session, sess.Host, sess.Role, sess.State, sess.Workers)
	}

	fmt.Fprintf(&b, "\nUp Next (next %d)\n", report.Limit)
	if len(report.UpNext) == 0 {
		b.WriteString("  (none)\n")
	}
	for _, item := range report.UpNext {
		appendSummaryItemLine(&b, cmp.Or(item.Priority, "-"), formatSummaryRef(multiRepo, item.Repo, item.Number), item.Title, multiRepo, item.Repo, ", ", item.Milestone, whenStr(item.Ready, "ready"))
	}

	if len(report.Blocked) > 0 {
		fmt.Fprintf(&b, "\nBlocked (%d)\n", len(report.Blocked))
		for _, item := range report.Blocked {
			appendSummaryItemLine(&b, cmp.Or(item.Priority, "-"), formatSummaryRef(multiRepo, item.Repo, item.Number), item.Title, multiRepo, item.Repo, "; ", strings.Join(item.Labels, ", "))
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
