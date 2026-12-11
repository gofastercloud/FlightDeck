package bsq

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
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

// RepoIssues holds the fetched issues (or error) for a single owner/repo.
type RepoIssues struct {
	Repo             string
	Issues           []IssueItem
	Err              string
	RateLimitResetAt time.Time
}

// IssueFetcher retrieves open issues for a repo (injectable for tests).
type IssueFetcher func(repo string) ([]IssueItem, error)

// DefaultIssueFetcherWithLimit returns an IssueFetcher that uses the configured
// GitHub App when present, falling back to `gh issue list` otherwise,
// with the specified per-repo limit (resolving via config.go when limit <= 0).
func DefaultIssueFetcherWithLimit(limit int64) IssueFetcher {
	workdir, _ := os.Getwd()
	resolvedLimit := ResolveInt64Config(limit, workdir, EnvIssuesLimit, DefaultIssuesLimit, nil)
	return func(repo string) ([]IssueItem, error) {
		return defaultIssueFetcherWithContext(context.Background(), workdir, resolvedLimit, repo)
	}
}

func defaultIssueFetcherWithContext(ctx context.Context, workdir string, resolvedLimit int64, repo string) ([]IssueItem, error) {
	if cfg, ok, err := ResolveGHAppConfig(workdir, nil); err != nil {
		return nil, err
	} else if ok {
		return fetchIssuesViaGHApp(ctx, cfg, repo, int(resolvedLimit))
	}
	return fetchIssueList(
		"issue", "list", "-R", repo, "--state", "open",
		"--limit", strconv.FormatInt(resolvedLimit, 10),
		"--json", "number,title,url,labels,milestone,state,updatedAt",
	)
}

func fetchIssuesViaGHApp(ctx context.Context, cfg GHAppConfig, fullRepo string, limit int) ([]IssueItem, error) {
	owner, repo, err := splitOwnerRepo(fullRepo)
	if err != nil {
		return nil, err
	}
	ts := NewGHAppTokenSource(cfg)
	client := NewGHClient(cfg.APIBaseURL, ts.For("cos", repo), cfg.HTTPClient)
	return client.ListIssues(ctx, owner, repo, GHIssueListOpts{
		State: "open",
		Limit: limit,
	})
}

// DefaultIssueFetcher invokes `gh issue list` using the configured issue limit.
func DefaultIssueFetcher(repo string) ([]IssueItem, error) {
	return DefaultIssueFetcherWithLimit(0)(repo)
}

func fetchIssueList(args ...string) ([]IssueItem, error) {
	out, err := RunGHOutput(context.Background(), GHExecOptions{}, args...)
	if err != nil {
		return nil, err
	}
	var items []IssueItem
	if len(strings.TrimSpace(string(out))) == 0 {
		return items, nil
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// ResolveIssuesRepos resolves target GitHub repositories for `flightdeck issues`:
//   - explicit repos (from --repo or positional args) take precedence unless --all-repos is set
//   - when --all-repos is set with a project (flag or BSQ_PROJECT), all project repos are aggregated
//   - in PM mode (--project <X> without --all-repos), uses the current repo (or BSQ_REPOS)
//     and falls back to project repos if no current repo is detected
//   - otherwise uses DetectRepos(explicit)
func ResolveIssuesRepos(project string, explicit []string, allRepos bool, fleetOpts FleetOptions) []string {
	return resolveIssuesReposWith(project, explicit, allRepos, fleetOpts, DetectRepos, DetectProjectRepos)
}

func resolveIssuesReposWith(
	project string,
	explicit []string,
	allRepos bool,
	fleetOpts FleetOptions,
	detectCurrent func([]string) []string,
	detectProject func(string, []string, FleetOptions) []string,
) []string {
	p := strings.TrimSpace(project)
	if allRepos {
		if p == "" {
			p = LookupEnv(nil, "BSQ_PROJECT")
		}
		if p != "" {
			return detectProject(p, explicit, fleetOpts)
		}
		return detectCurrent(explicit)
	}
	if len(explicit) > 0 {
		return explicit
	}
	if p != "" {
		if current := detectCurrent(nil); len(current) > 0 {
			return current
		}
		return detectProject(p, nil, fleetOpts)
	}
	return detectCurrent(nil)
}

// issuePriorityRank returns 0 for P0, 1 for P1, 2 for P2, and 3 for unlabelled.
func issuePriorityRank(item IssueItem) (int, string) {
	bestRank := 3
	bestLabel := ""
	for _, l := range item.Labels {
		switch strings.ToUpper(strings.TrimSpace(l.Name)) {
		case "P0":
			return 0, "P0"
		case "P1":
			if bestRank > 1 {
				bestRank = 1
				bestLabel = "P1"
			}
		case "P2":
			if bestRank > 2 {
				bestRank = 2
				bestLabel = "P2"
			}
		}
	}
	return bestRank, bestLabel
}

// issueLifecycleRank returns 0 for blocked, 1 for dispatched, 2 for ready, and 3 for other.
func issueLifecycleRank(item IssueItem) (int, string) {
	bestRank := 3
	bestLabel := ""
	for _, l := range item.Labels {
		switch strings.ToLower(strings.TrimSpace(l.Name)) {
		case "blocked":
			return 0, "blocked"
		case "dispatched":
			if bestRank > 1 {
				bestRank = 1
				bestLabel = "dispatched"
			}
		case "ready":
			if bestRank > 2 {
				bestRank = 2
				bestLabel = "ready"
			}
		}
	}
	return bestRank, bestLabel
}

// IssuePriorityLabel returns the canonical priority label ("P0", "P1", "P2") or "" if unlabelled.
func IssuePriorityLabel(item IssueItem) string {
	_, label := issuePriorityRank(item)
	return label
}

// IssueLifecycleLabel returns the canonical lifecycle label ("blocked", "dispatched", "ready") or "" if none.
func IssueLifecycleLabel(item IssueItem) string {
	_, label := issueLifecycleRank(item)
	return label
}

// SortIssues sorts issues deterministically in-place by:
//  1. Priority label: P0 -> P1 -> P2 -> unlabelled
//  2. Lifecycle label: blocked -> dispatched -> ready -> other
//  3. Issue number ascending
func SortIssues(items []IssueItem) {
	sort.SliceStable(items, func(i, j int) bool {
		pi, _ := issuePriorityRank(items[i])
		pj, _ := issuePriorityRank(items[j])
		if pi != pj {
			return pi < pj
		}
		li, _ := issueLifecycleRank(items[i])
		lj, _ := issueLifecycleRank(items[j])
		if li != lj {
			return li < lj
		}
		return items[i].Number < items[j].Number
	})
}

// RenderIssuesBoard formats the priority-sorted issues board with OSC 8 hyperlinks.
func RenderIssuesBoard(results []RepoIssues, now time.Time) string {
	return RenderIssuesBoardWithWidth(results, now, 100)
}

// RenderIssuesBoardWithWidth formats the issues board constrained to width terminal columns
// so each issue row fits on a single line without wrapping.
func RenderIssuesBoardWithWidth(results []RepoIssues, now time.Time, width int) string {
	if width <= 0 {
		width = 80
	}
	total := 0
	var rateLimitReset time.Time
	deduped := make([]RepoIssues, len(results))
	for i, r := range results {
		deduped[i] = r
		if !r.RateLimitResetAt.IsZero() && (rateLimitReset.IsZero() || r.RateLimitResetAt.After(rateLimitReset)) {
			rateLimitReset = r.RateLimitResetAt
		}
		if r.Err != "" && len(r.Issues) == 0 {
			continue
		}
		deduped[i].Issues = deduplicateIssues(r.Issues)
		total += len(deduped[i].Issues)
	}

	var b strings.Builder
	titlePlain := fmt.Sprintf("OPEN ISSUES (%d)", total)
	hintPlain := "  (Cmd+Click #ID • press r to refresh)"
	timePlain := fmt.Sprintf("  •  %s", now.Format("15:04:05"))
	switch {
	case len([]rune(titlePlain))+len([]rune(hintPlain))+len([]rune(timePlain)) <= width:
		fmt.Fprintf(&b, "\033[1;36m%s\033[0m\033[90m%s\033[0m%s\n", titlePlain, hintPlain, timePlain)
	case len([]rune(titlePlain))+len([]rune(timePlain)) <= width:
		fmt.Fprintf(&b, "\033[1;36m%s\033[0m%s\n", titlePlain, timePlain)
	default:
		fmt.Fprintf(&b, "\033[1;36m%s\033[0m\n", trunc(titlePlain+timePlain, width))
	}
	b.WriteString("\033[90m" + strings.Repeat("─", minInt(width, 100)) + "\033[0m\n")
	if !rateLimitReset.IsZero() {
		fmt.Fprintf(&b, "\033[33m%s\033[0m\n", trunc(FormatRateLimitStatus(rateLimitReset), width))
	}

	if len(results) == 0 {
		b.WriteString(trunc("No repo configured. Pass --repo owner/repo or set BSQ_REPOS.", width) + "\n")
		return b.String()
	}

	multiRepo := len(deduped) > 1
	for _, r := range deduped {
		fmt.Fprintf(&b, "\n\033[1m[%s]\033[0m\n", trunc(r.Repo, maxInt(1, width-2)))
		if r.Err != "" && len(r.Issues) == 0 {
			if !r.RateLimitResetAt.IsZero() {
				fmt.Fprintf(&b, "  \033[33m%s\033[0m\n", trunc(FormatRateLimitStatus(r.RateLimitResetAt), maxInt(1, width-2)))
			} else {
				fmt.Fprintf(&b, "  \033[31mError:\033[0m %s\n", trunc(r.Err, maxInt(1, width-9)))
			}
			continue
		}
		if len(r.Issues) == 0 {
			b.WriteString("  No open issues.\n")
			continue
		}

		sorted := make([]IssueItem, len(r.Issues))
		copy(sorted, r.Issues)
		SortIssues(sorted)

		for _, issue := range sorted {
			b.WriteString(formatIssueRow(r.Repo, multiRepo, issue, now, width))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func shortRepoName(repo string) string {
	repo = strings.TrimSpace(repo)
	if idx := strings.LastIndex(repo, "/"); idx >= 0 && idx+1 < len(repo) {
		return repo[idx+1:]
	}
	return repo
}

func deduplicateIssues(items []IssueItem) []IssueItem {
	seen := make(map[int]struct{}, len(items))
	out := make([]IssueItem, 0, len(items))
	for _, item := range items {
		if _, ok := seen[item.Number]; ok {
			continue
		}
		seen[item.Number] = struct{}{}
		out = append(out, item)
	}
	return out
}

func deduplicateRepoList(repos []string) []string {
	seen := make(map[string]struct{}, len(repos))
	out := make([]string, 0, len(repos))
	for _, r := range repos {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if _, ok := seen[r]; ok {
			continue
		}
		seen[r] = struct{}{}
		out = append(out, r)
	}
	return out
}

func formatIssueRow(repo string, multiRepo bool, issue IssueItem, now time.Time, width int) string {
	idText := fmt.Sprintf("#%d", issue.Number)
	if multiRepo && strings.TrimSpace(repo) != "" {
		idText = fmt.Sprintf("%s#%d", shortRepoName(repo), issue.Number)
	}
	idRunes := len([]rune(idText))
	idWidth := maxInt(5, idRunes)
	idCell := osc8(issue.URL, idText) + strings.Repeat(" ", idWidth-idRunes)

	prioPlain, prioANSI := formatIssuePriorityBadge(issue)
	lifePlain, lifeANSI := formatIssueLifecycleBadge(issue, width < 64)
	ago := shortAgo(now, issue.UpdatedAt)

	// Layout: "  <id>  <prio>  <life>  <title>  <ago>"
	fixed := 2 + idWidth + 2 + len([]rune(prioPlain)) + 2 + len([]rune(lifePlain)) + 2 + 2 + len([]rune(ago))
	showAgo := true
	if width-fixed < 12 {
		// Drop updated-at column on very narrow panes so title remains readable.
		showAgo = false
		fixed = 2 + idWidth + 2 + len([]rune(prioPlain)) + 2 + len([]rune(lifePlain)) + 2
	}

	titleW := maxInt(4, width-fixed)
	title := trunc(issue.Title, titleW)
	if showAgo {
		return fmt.Sprintf("  %s  %s  %s  %-*s  %s", idCell, prioANSI, lifeANSI, titleW, title, ago)
	}
	return fmt.Sprintf("  %s  %s  %s  %s", idCell, prioANSI, lifeANSI, title)
}

func formatIssuePriorityBadge(issue IssueItem) (plain, ansi string) {
	switch IssuePriorityLabel(issue) {
	case "P0":
		return "P0", "\033[1;31mP0\033[0m"
	case "P1":
		return "P1", "\033[33mP1\033[0m"
	case "P2":
		return "P2", "\033[36mP2\033[0m"
	default:
		return "--", "\033[90m--\033[0m"
	}
}

func formatIssueLifecycleBadge(issue IssueItem, compact bool) (plain, ansi string) {
	label := IssueLifecycleLabel(issue)
	if compact {
		switch label {
		case "blocked":
			return "BLK", "\033[31mBLK\033[0m"
		case "dispatched":
			return "DSP", "\033[36mDSP\033[0m"
		case "ready":
			return "RDY", "\033[32mRDY\033[0m"
		default:
			return "---", "\033[90m---\033[0m"
		}
	}
	switch label {
	case "blocked":
		return "BLOCKED   ", "\033[31mBLOCKED   \033[0m"
	case "dispatched":
		return "DISPATCHED", "\033[36mDISPATCHED\033[0m"
	case "ready":
		return "READY     ", "\033[32mREADY     \033[0m"
	default:
		return "OPEN      ", "\033[90mOPEN      \033[0m"
	}
}

// RunIssuesBoard runs the live priority-sorted GitHub Issues dashboard loop (or once if once=true).
// If repos is empty and detectRepos is non-nil, it re-probes on each refresh so greenfield
// repositories appear automatically once a GitHub remote is configured.
func RunIssuesBoard(repos []string, detectRepos func() []string, interval time.Duration, once bool, out io.Writer, fetcher IssueFetcher) {
	useDefaultFetcher := fetcher == nil
	if interval <= 0 {
		interval = DefaultIssuesPoll
	}

	if !once {
		_, _ = fmt.Fprint(out, "\033[?1049h\033[?25l")
		defer fmt.Fprint(out, "\033[?25h\033[?1049l")
	}

	workdir, _ := os.Getwd()
	resolvedLimit := ResolveInt64Config(0, workdir, EnvIssuesLimit, DefaultIssuesLimit, nil)
	lastIssues := make(map[string][]IssueItem)
	renderOnce := func(force bool) {
		currentRepos := repos
		if len(currentRepos) == 0 && detectRepos != nil {
			currentRepos = detectRepos()
		}
		currentRepos = deduplicateRepoList(currentRepos)
		ctx := context.Background()
		if force {
			ctx = WithGHForceRefresh(ctx)
		}
		var results []RepoIssues
		for _, repo := range currentRepos {
			var issues []IssueItem
			var err error
			if useDefaultFetcher {
				issues, err = defaultIssueFetcherWithContext(ctx, workdir, resolvedLimit, repo)
			} else {
				issues, err = fetcher(repo)
			}
			if err == nil {
				lastIssues[repo] = issues
			}
			res := RepoIssues{Repo: repo, Issues: issues}
			if st, blocked := CurrentGHRateLimitStatus(""); blocked {
				res.RateLimitResetAt = st.ResetAt
			}
			if err != nil {
				var isRLErr bool
				if rlErr, ok := IsGHRateLimitError(err); ok {
					res.RateLimitResetAt = rlErr.ResetAt
					isRLErr = true
				}
				if prev, ok := lastIssues[repo]; ok && len(prev) > 0 && (!res.RateLimitResetAt.IsZero() || isRLErr) {
					res.Issues = prev
				} else {
					res.Err = err.Error()
				}
			}
			results = append(results, res)
		}
		if !once {
			_, _ = fmt.Fprint(out, "\033[H\033[2J")
		}
		_, _ = fmt.Fprint(out, RenderIssuesBoardWithWidth(results, time.Now(), detectPRBoardWidth()))
	}

	renderOnce(false)
	if once {
		return
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	keyCh := startKeyReader()
	timer := time.NewTimer(JitteredInterval(interval, 0.15))
	defer timer.Stop()

	for {
		select {
		case <-sigCh:
			return
		case k := <-keyCh:
			if k == 'r' || k == 'R' {
				renderOnce(true)
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(JitteredInterval(interval, 0.15))
			}
		case <-timer.C:
			renderOnce(false)
			timer.Reset(JitteredInterval(interval, 0.15))
		}
	}
}
