package bsq

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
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
	return fetchGHJSONList[IssueItem](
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
	return NewGHClient(cfg.APIBaseURL, NewGHAppTokenSource(cfg).For("cos", repo), cfg.HTTPClient).ListIssues(ctx, owner, repo, GHIssueListOpts{
		State: "open",
		Limit: limit,
	})
}

// DefaultIssueFetcher invokes `gh issue list` using the configured issue limit.
func DefaultIssueFetcher(repo string) ([]IssueItem, error) {
	return DefaultIssueFetcherWithLimit(0)(repo)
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

func bestLabelRank(labels []IssueLabel, ranks map[string]int, canonical map[string]string, normalize func(string) string) (int, string) {
	bestRank, bestLabel := len(ranks), ""
	for _, l := range labels {
		key := normalize(strings.TrimSpace(l.Name))
		if r, ok := ranks[key]; ok && r < bestRank {
			bestRank = r
			bestLabel = canonical[key]
			if r == 0 {
				return 0, bestLabel
			}
		}
	}
	return bestRank, bestLabel
}

var (
	priorityRanks  = map[string]int{"P0": 0, "P1": 1, "P2": 2}
	priorityCanon  = map[string]string{"P0": "P0", "P1": "P1", "P2": "P2"}
	lifecycleRanks = map[string]int{"blocked": 0, "dispatched": 1, "ready": 2}
	lifecycleCanon = map[string]string{"blocked": "blocked", "dispatched": "dispatched", "ready": "ready"}
)

func issuePriorityRank(item IssueItem) (int, string) {
	return bestLabelRank(item.Labels, priorityRanks, priorityCanon, strings.ToUpper)
}

func issueLifecycleRank(item IssueItem) (int, string) {
	return bestLabelRank(item.Labels, lifecycleRanks, lifecycleCanon, strings.ToLower)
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
	renderBoardHeader(&b, fmt.Sprintf("OPEN ISSUES (%d)", total), now, width, rateLimitReset)
	if len(results) == 0 {
		b.WriteString(trunc("No repo configured. Pass --repo owner/repo or set BSQ_REPOS.", width) + "\n")
		return b.String()
	}

	multiRepo := len(deduped) > 1
	for _, r := range deduped {
		if renderRepoSectionStatus(&b, r.Repo, r.Err, r.RateLimitResetAt, len(r.Issues) == 0, width) {
			continue
		}
		if len(r.Issues) == 0 {
			b.WriteString("  No open issues.\n")
			continue
		}
		sorted := append([]IssueItem(nil), r.Issues...)
		SortIssues(sorted)
		for _, issue := range sorted {
			b.WriteString(formatIssueRow(r.Repo, multiRepo, issue, now, width))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func deduplicateIssues(items []IssueItem) []IssueItem {
	seen := make(map[int]struct{}, len(items))
	out := make([]IssueItem, 0, len(items))
	for _, item := range items {
		if _, ok := seen[item.Number]; !ok {
			seen[item.Number] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}

func deduplicateRepoList(repos []string) []string {
	seen := make(map[string]struct{}, len(repos))
	out := make([]string, 0, len(repos))
	for _, r := range repos {
		if r = strings.TrimSpace(r); r != "" {
			if _, ok := seen[r]; !ok {
				seen[r] = struct{}{}
				out = append(out, r)
			}
		}
	}
	return out
}

type badgePair struct {
	plain string
	ansi  string
}

var (
	issuePriorityBadges = map[string]badgePair{
		"P0": {"P0", "\033[1;31mP0\033[0m"},
		"P1": {"P1", "\033[33mP1\033[0m"},
		"P2": {"P2", "\033[36mP2\033[0m"},
		"":   {"--", "\033[90m--\033[0m"},
	}
	issueLifecycleCompact = map[string]badgePair{
		"blocked":    {"BLK", "\033[31mBLK\033[0m"},
		"dispatched": {"DSP", "\033[36mDSP\033[0m"},
		"ready":      {"RDY", "\033[32mRDY\033[0m"},
		"":           {"---", "\033[90m---\033[0m"},
	}
	issueLifecycleFull = map[string]badgePair{
		"blocked":    {"BLOCKED   ", "\033[31mBLOCKED   \033[0m"},
		"dispatched": {"DISPATCHED", "\033[36mDISPATCHED\033[0m"},
		"ready":      {"READY     ", "\033[32mREADY     \033[0m"},
		"":           {"OPEN      ", "\033[90mOPEN      \033[0m"},
	}
)

func formatIssueRow(repo string, multiRepo bool, issue IssueItem, now time.Time, width int) string {
	idText := fmt.Sprintf("#%d", issue.Number)
	if multiRepo && strings.TrimSpace(repo) != "" {
		idText = fmt.Sprintf("%s#%d", shortRepoName(repo), issue.Number)
	}
	idRunes := len([]rune(idText))
	idWidth := max(5, idRunes)
	idCell := osc8(issue.URL, idText) + strings.Repeat(" ", idWidth-idRunes)

	prio := issuePriorityBadges[IssuePriorityLabel(issue)]
	lifeTable := issueLifecycleFull
	if width < 64 {
		lifeTable = issueLifecycleCompact
	}
	life := lifeTable[IssueLifecycleLabel(issue)]
	ago := shortAgo(now, issue.UpdatedAt)

	fixed := 2 + idWidth + 2 + len([]rune(prio.plain)) + 2 + len([]rune(life.plain)) + 2 + 2 + len([]rune(ago))
	showAgo := width-fixed >= 12
	if !showAgo {
		fixed = 2 + idWidth + 2 + len([]rune(prio.plain)) + 2 + len([]rune(life.plain)) + 2
	}
	titleW := max(4, width-fixed)
	title := trunc(issue.Title, titleW)
	if showAgo {
		return fmt.Sprintf("  %s  %s  %s  %-*s  %s", idCell, prio.ansi, life.ansi, titleW, title, ago)
	}
	return fmt.Sprintf("  %s  %s  %s  %s", idCell, prio.ansi, life.ansi, title)
}

// RunIssuesBoard runs the live priority-sorted GitHub Issues dashboard loop (or once if once=true).
// If repos is empty and detectRepos is non-nil, it re-probes on each refresh so greenfield
// repositories appear automatically once a GitHub remote is configured.
func RunIssuesBoard(repos []string, detectRepos func() []string, interval time.Duration, once bool, out io.Writer, fetcher IssueFetcher) {
	workdir, _ := os.Getwd()
	resolvedLimit := ResolveInt64Config(0, workdir, EnvIssuesLimit, DefaultIssuesLimit, nil)
	runRepoBoardLoop(
		repos, detectRepos, true, interval, DefaultIssuesPoll, once, out,
		func(ctx context.Context, repo string) ([]IssueItem, error) {
			if fetcher == nil {
				return defaultIssueFetcherWithContext(ctx, workdir, resolvedLimit, repo)
			}
			return fetcher(repo)
		},
		nil,
		func(repo string, items []IssueItem, errMsg string, rlReset time.Time) RepoIssues {
			return RepoIssues{Repo: repo, Issues: items, Err: errMsg, RateLimitResetAt: rlReset}
		},
		RenderIssuesBoardWithWidth,
	)
}
