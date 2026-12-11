package bsq

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const mergedPRRetention = 5 * time.Minute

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

// RepoPRs holds the fetched PRs (or error) for a single owner/repo.
type RepoPRs struct {
	Repo             string
	PRs              []PRItem
	Err              string
	RateLimitResetAt time.Time
}

// PRFetcher retrieves open PRs for a repo (injectable for tests).
type PRFetcher func(repo string) ([]PRItem, error)

// DefaultPRFetcher fetches open and recently merged pull requests using the
// configured GitHub App when present, falling back to `gh pr list` otherwise.
func DefaultPRFetcher(repo string) ([]PRItem, error) {
	return defaultPRFetcherWithContext(context.Background(), repo)
}

func defaultPRFetcherWithContext(ctx context.Context, repo string) ([]PRItem, error) {
	if cfg, ok, err := ResolveGHAppConfig("", nil); err != nil {
		return nil, err
	} else if ok {
		return fetchPRsViaGHApp(ctx, cfg, repo)
	}

	openPRs, err := fetchPRList(
		"pr", "list", "-R", repo, "--state", "open",
		"--json", "number,title,url,headRefName,headRefOid,baseRefName,mergeStateStatus,statusCheckRollup,files,reviewDecision,isDraft,state,updatedAt",
	)
	if err != nil {
		return nil, err
	}

	mergedPRs, err := fetchPRList(
		"pr", "list", "-R", repo, "--state", "merged", "--limit", "10",
		"--json", "number,title,url,headRefName,reviewDecision,isDraft,state,updatedAt,mergedAt,body,comments,reviews",
	)
	if err != nil {
		return openPRs, nil
	}

	return mergeOpenAndMergedPRs(openPRs, mergedPRs), nil
}

func fetchPRsViaGHApp(ctx context.Context, cfg GHAppConfig, fullRepo string) ([]PRItem, error) {
	owner, repo, err := splitOwnerRepo(fullRepo)
	if err != nil {
		return nil, err
	}
	ts := NewGHAppTokenSource(cfg)
	client := NewGHClient(cfg.APIBaseURL, ts.For("cos", repo), cfg.HTTPClient)

	openPRs, err := client.ListPullRequests(ctx, owner, repo, "open", 30)
	if err != nil {
		return nil, err
	}
	mergedPRs, err := client.ListPullRequests(ctx, owner, repo, "merged", 10)
	if err != nil {
		return openPRs, nil
	}
	return mergeOpenAndMergedPRs(openPRs, mergedPRs), nil
}

func mergeOpenAndMergedPRs(openPRs, mergedPRs []PRItem) []PRItem {
	seen := make(map[int]struct{}, len(openPRs))
	for _, pr := range openPRs {
		seen[pr.Number] = struct{}{}
	}
	for _, pr := range mergedPRs {
		if _, ok := seen[pr.Number]; ok {
			continue
		}
		seen[pr.Number] = struct{}{}
		openPRs = append(openPRs, pr)
	}
	return openPRs
}

func splitOwnerRepo(fullRepo string) (string, string, error) {
	parts := strings.Split(strings.TrimSpace(fullRepo), "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", "", fmt.Errorf("invalid GitHub repository %q (expected owner/repo)", fullRepo)
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), nil
}

func fetchPRList(args ...string) ([]PRItem, error) {
	out, err := RunGHOutput(context.Background(), GHExecOptions{}, args...)
	if err != nil {
		return nil, err
	}
	var items []PRItem
	if len(strings.TrimSpace(string(out))) == 0 {
		return items, nil
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// MergeApprovalLabel returns "Approved by CTO" when any review, comment, or PR body
// contains a CTO approval/merge marker, otherwise "Approved by Owner".
func MergeApprovalLabel(pr PRItem) string {
	hasCTOMarker := func(s string) bool {
		lower := strings.ToLower(s)
		return strings.Contains(lower, "approved by cto") || strings.Contains(lower, "merged by cto")
	}
	for _, rev := range pr.Reviews {
		if hasCTOMarker(rev.Body) {
			return "Approved by CTO"
		}
	}
	for _, c := range pr.Comments {
		if hasCTOMarker(c.Body) {
			return "Approved by CTO"
		}
	}
	if hasCTOMarker(pr.Body) {
		return "Approved by CTO"
	}
	return "Approved by Owner"
}

var flightDeckTaskTrailerRe = regexp.MustCompile(`(?m)^(?:BSQ|FlightDeck)-Task:\s*([a-zA-Z0-9._-]+)\s*$`)

// EnrichPRsWithTelemetry populates CriticBadge and MQBadge on each PRItem using
// repo-local .bsq/verdicts/*.json and .bsq/mq/queue.json.
func EnrichPRsWithTelemetry(workdir string, prs []PRItem) []PRItem {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" || len(prs) == 0 {
		return prs
	}

	mqByPR, mqByBranch := loadMQTelemetryMaps(workdir)
	verdictsByTask, verdictsBySHA := loadCriticTelemetryMaps(workdir)
	if len(mqByPR) == 0 && len(mqByBranch) == 0 && len(verdictsByTask) == 0 && len(verdictsBySHA) == 0 {
		return prs
	}

	out := make([]PRItem, len(prs))
	copy(out, prs)
	for i := range out {
		pr := &out[i]
		var taskID string

		if item, ok := matchPRToMQItem(*pr, mqByPR, mqByBranch); ok {
			if badge := formatMQBadge(item.State); badge != "" {
				pr.MQBadge = badge
			}
			if item.TaskID != "" {
				taskID = item.TaskID
			}
		}

		if taskID == "" {
			taskID = extractPRTaskTrailer(pr.Body)
		}

		if verdict, ok := matchPRToCriticVerdict(*pr, taskID, verdictsByTask, verdictsBySHA); ok {
			pr.CriticBadge = formatCriticBadge(verdict, pr.HeadRefOid)
		}
	}
	return out
}

func loadMQTelemetryMaps(workdir string) (map[int]MQItem, map[string]MQItem) {
	byPR := make(map[int]MQItem)
	byBranch := make(map[string]MQItem)
	if _, err := os.Stat(MQStorePath(workdir)); err != nil {
		return byPR, byBranch
	}
	store, err := LoadMQStore(workdir)
	if err != nil {
		return byPR, byBranch
	}
	for _, item := range store.Items {
		if item.PRNumber > 0 {
			if prev, exists := byPR[item.PRNumber]; !exists || item.UpdatedAt.After(prev.UpdatedAt) {
				byPR[item.PRNumber] = item
			}
		}
		if b := strings.TrimSpace(item.Branch); b != "" {
			if prev, exists := byBranch[b]; !exists || item.UpdatedAt.After(prev.UpdatedAt) {
				byBranch[b] = item
			}
		}
	}
	return byPR, byBranch
}

func loadCriticTelemetryMaps(workdir string) (map[string]CriticVerdict, map[string]CriticVerdict) {
	byTask := make(map[string]CriticVerdict)
	bySHA := make(map[string]CriticVerdict)
	verdictsDir := ResolveRepoStatePath(workdir, "verdicts")
	entries, err := os.ReadDir(verdictsDir)
	if err != nil {
		return byTask, bySHA
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(verdictsDir, entry.Name()))
		if err != nil {
			continue
		}
		var v CriticVerdict
		if err := json.Unmarshal(raw, &v); err != nil {
			continue
		}
		if v.TaskID == "" || (v.Verdict != VerdictPass && v.Verdict != VerdictFail) {
			continue
		}
		if prev, exists := byTask[v.TaskID]; !exists || isNewerCriticVerdict(v, prev) {
			byTask[v.TaskID] = v
		}
		if sha := strings.ToLower(strings.TrimSpace(v.HeadSHA)); sha != "" {
			if prev, exists := bySHA[sha]; !exists || isNewerCriticVerdict(v, prev) {
				bySHA[sha] = v
			}
		}
	}
	return byTask, bySHA
}

func isNewerCriticVerdict(candidate, current CriticVerdict) bool {
	if candidate.Attempt != current.Attempt {
		return candidate.Attempt > current.Attempt
	}
	return candidate.CreatedAt.After(current.CreatedAt)
}

func matchPRToMQItem(pr PRItem, byPR map[int]MQItem, byBranch map[string]MQItem) (MQItem, bool) {
	if pr.Number > 0 {
		if item, ok := byPR[pr.Number]; ok {
			return item, true
		}
	}
	if b := strings.TrimSpace(pr.HeadRefName); b != "" {
		if item, ok := byBranch[b]; ok {
			return item, true
		}
	}
	return MQItem{}, false
}

func extractPRTaskTrailer(body string) string {
	m := flightDeckTaskTrailerRe.FindStringSubmatch(body)
	if len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func matchPRToCriticVerdict(pr PRItem, taskID string, byTask, bySHA map[string]CriticVerdict) (CriticVerdict, bool) {
	if taskID != "" {
		if v, ok := byTask[taskID]; ok {
			return v, true
		}
	}
	if sha := strings.ToLower(strings.TrimSpace(pr.HeadRefOid)); sha != "" {
		if v, ok := bySHA[sha]; ok {
			return v, true
		}
	}
	if pr.Number > 0 {
		if v, ok := byTask[fmt.Sprintf("pr-%d", pr.Number)]; ok {
			return v, true
		}
	}
	if b := strings.TrimSpace(pr.HeadRefName); b != "" {
		if v, ok := byTask[b]; ok {
			return v, true
		}
		if v, ok := byTask[sanitiseToken(b)]; ok {
			return v, true
		}
	}
	return CriticVerdict{}, false
}

func formatCriticBadge(v CriticVerdict, headRefOid string) string {
	prSHA := strings.TrimSpace(headRefOid)
	vSHA := strings.TrimSpace(v.HeadSHA)
	if prSHA != "" && vSHA != "" && !strings.EqualFold(prSHA, vSHA) {
		return "CRITIC:STALE"
	}
	switch v.Verdict {
	case VerdictPass:
		return "CRITIC:PASS"
	case VerdictFail:
		return "CRITIC:FAIL"
	default:
		return ""
	}
}

func formatMQBadge(state MQState) string {
	switch state {
	case MQStateQueued:
		return "MQ:QUEUED"
	case MQStatePrecheck:
		return "MQ:PRECHECK"
	case MQStateBatchVerify:
		return "MQ:BATCH"
	case MQStateBisecting:
		return "MQ:BISECT"
	case MQStateLanding:
		return "MQ:LANDING"
	case MQStateEjected:
		return "MQ:EJECTED"
	case MQStateMerged:
		return "MQ:MERGED"
	default:
		return ""
	}
}

func formatPRBadgesForWidth(pr PRItem, availForTitleBranchAndBadges int) (badgePlain, badgeANSI string) {
	var parts []string
	var ansiParts []string
	if pr.CriticBadge != "" {
		parts = append(parts, pr.CriticBadge)
		ansiParts = append(ansiParts, colourBadge(pr.CriticBadge, pr.CriticBadge))
	}
	if pr.MQBadge != "" {
		parts = append(parts, pr.MQBadge)
		ansiParts = append(ansiParts, colourBadge(pr.MQBadge, pr.MQBadge))
	}
	if len(parts) == 0 {
		return "", ""
	}

	fullPlain := strings.Join(parts, " ")
	if availForTitleBranchAndBadges-(2+len([]rune(fullPlain))) >= 16 {
		return fullPlain, strings.Join(ansiParts, " ")
	}

	var compactParts []string
	var compactANSI []string
	for _, p := range parts {
		cp := compactBadgeLabel(p)
		compactParts = append(compactParts, cp)
		compactANSI = append(compactANSI, colourBadge(p, cp))
	}
	compactPlain := strings.Join(compactParts, " ")
	if availForTitleBranchAndBadges-(2+len([]rune(compactPlain))) >= 12 {
		return compactPlain, strings.Join(compactANSI, " ")
	}
	return "", ""
}

func compactBadgeLabel(badge string) string {
	switch {
	case strings.HasPrefix(badge, "CRITIC:"):
		return "C:" + strings.TrimPrefix(badge, "CRITIC:")
	case strings.HasPrefix(badge, "MQ:"):
		return "M:" + strings.TrimPrefix(badge, "MQ:")
	default:
		return badge
	}
}

func colourBadge(badge, text string) string {
	switch badge {
	case "CRITIC:PASS":
		return "\033[32m" + text + "\033[0m"
	case "CRITIC:FAIL", "MQ:EJECTED":
		return "\033[31m" + text + "\033[0m"
	case "CRITIC:STALE", "MQ:BISECT":
		return "\033[33m" + text + "\033[0m"
	case "MQ:MERGED":
		return "\033[35m" + text + "\033[0m"
	case "MQ:QUEUED", "MQ:PRECHECK", "MQ:BATCH", "MQ:LANDING":
		return "\033[36m" + text + "\033[0m"
	default:
		return text
	}
}

func isRecentlyMerged(pr PRItem, now time.Time) bool {
	return strings.EqualFold(pr.State, "MERGED") && !pr.MergedAt.IsZero() && now.Sub(pr.MergedAt) <= mergedPRRetention
}

// DetectRepos resolves repos from args -> BSQ_REPOS (fallback AGY_REPOS) -> `gh repo view`.
func DetectRepos(args []string) []string {
	if len(args) > 0 {
		return args
	}
	if env := LookupEnv(nil, "BSQ_REPOS"); env != "" {
		return strings.Fields(env)
	}
	if env := strings.TrimSpace(os.Getenv("AGY_REPOS")); env != "" {
		return strings.Fields(env)
	}
	if out, err := RunGHOutput(context.Background(), GHExecOptions{}, "repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner"); err == nil {
		if r := strings.TrimSpace(string(out)); r != "" {
			return []string{r}
		}
	}
	if owner, repo, err := ResolveGitHubRepo(""); err == nil {
		return []string{owner + "/" + repo}
	}
	return nil
}

// DetectProjectRepos discovers repositories across all tagged FlightDeck
// sessions in project via DiscoverFleet, merges them with any explicit repos,
// deduplicates, and returns them sorted.
func DetectProjectRepos(project string, explicit []string, opts FleetOptions) []string {
	seen := make(map[string]struct{})
	add := func(r string) {
		r = strings.TrimSpace(r)
		if r != "" {
			seen[r] = struct{}{}
		}
	}
	for _, r := range explicit {
		add(r)
	}
	if p := strings.TrimSpace(project); p != "" {
		opts.Project = p
		report := DiscoverFleet(opts)
		for _, s := range report.Sessions {
			for _, r := range s.Repos {
				add(r)
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// RenderPRBoard formats the PR board with OSC 8 hyperlinks and total open PR count.
func RenderPRBoard(results []RepoPRs, now time.Time) string {
	return RenderPRBoardWithWidth(results, now, 100)
}

// RenderPRBoardWithWidth formats the PR board constrained to width terminal columns
// so each PR row fits on a single line without wrapping.
func RenderPRBoardWithWidth(results []RepoPRs, now time.Time, width int) string {
	if width <= 0 {
		width = 80
	}
	total := 0
	var rateLimitReset time.Time
	for _, r := range results {
		if !r.RateLimitResetAt.IsZero() && (rateLimitReset.IsZero() || r.RateLimitResetAt.After(rateLimitReset)) {
			rateLimitReset = r.RateLimitResetAt
		}
		if r.Err != "" && len(r.PRs) == 0 {
			continue
		}
		for _, pr := range r.PRs {
			if !strings.EqualFold(pr.State, "MERGED") {
				total++
			}
		}
	}

	var b strings.Builder
	titlePlain := fmt.Sprintf("OPEN PULL REQUESTS (%d)", total)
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
		b.WriteString(trunc("No repo configured. Pass owner/repo args or set BSQ_REPOS.", width) + "\n")
		return b.String()
	}

	for _, r := range results {
		fmt.Fprintf(&b, "\n\033[1m[%s]\033[0m\n", trunc(r.Repo, maxInt(1, width-2)))
		if r.Err != "" && len(r.PRs) == 0 {
			if !r.RateLimitResetAt.IsZero() {
				fmt.Fprintf(&b, "  \033[33m%s\033[0m\n", trunc(FormatRateLimitStatus(r.RateLimitResetAt), maxInt(1, width-2)))
			} else {
				fmt.Fprintf(&b, "  \033[31mError:\033[0m %s\n", trunc(r.Err, maxInt(1, width-9)))
			}
			continue
		}
		visible := make([]PRItem, 0, len(r.PRs))
		for _, pr := range r.PRs {
			if !strings.EqualFold(pr.State, "MERGED") || isRecentlyMerged(pr, now) {
				visible = append(visible, pr)
			}
		}
		if len(visible) == 0 {
			b.WriteString("  No open pull requests.\n")
			continue
		}
		for _, pr := range visible {
			idText := fmt.Sprintf("#%d", pr.Number)
			idRunes := len([]rune(idText))
			idWidth := maxInt(6, idRunes)
			idCell := osc8(pr.URL, idText) + strings.Repeat(" ", idWidth-idRunes)

			if strings.EqualFold(pr.State, "MERGED") {
				ago := shortAgo(now, pr.MergedAt)
				approval := MergeApprovalLabel(pr)
				status := "MERGED"
				fixed := 2 + idWidth + 2 + 2 + 2 + len([]rune(status)) + 2 + len([]rune(ago)) + 4 + len([]rune(approval))
				if width-fixed < 16 && len([]rune(approval)) > 8 {
					maxApp := maxInt(8, width-(fixed-len([]rune(approval))+16))
					approval = trunc(approval, maxApp)
					fixed = 2 + idWidth + 2 + 2 + 2 + len([]rune(status)) + 2 + len([]rune(ago)) + 4 + len([]rune(approval))
				}
				titleW, branchW := fitPRTitleAndBranch(width - fixed)
				rowFmt := fmt.Sprintf("  %%s  %%-%ds  \033[36m%%-%ds\033[0m  \033[35m%%s\033[0m  %%s  \033[90m(%%s)\033[0m\n", titleW, branchW)
				fmt.Fprintf(&b, rowFmt,
					idCell,
					trunc(pr.Title, titleW),
					trunc(pr.HeadRefName, branchW),
					status,
					ago,
					approval,
				)
				continue
			}

			status := pr.ReviewDecision
			if status == "" {
				if pr.IsDraft {
					status = "DRAFT"
				} else {
					status = "OPEN"
				}
			}
			status = trunc(status, 10)
			ago := shortAgo(now, pr.UpdatedAt)
			fixed := 2 + idWidth + 2 + 2 + 2 + 10 + 2 + len([]rune(ago))
			badgePlain, badgeANSI := formatPRBadgesForWidth(pr, width-fixed)
			if badgePlain != "" {
				fixed += 2 + len([]rune(badgePlain))
			}
			titleW, branchW := fitPRTitleAndBranch(width - fixed)
			if badgeANSI != "" {
				rowFmt := fmt.Sprintf("  %%s  %%-%ds  \033[36m%%-%ds\033[0m  %%-10s  %%s  %%s\n", titleW, branchW)
				fmt.Fprintf(&b, rowFmt,
					idCell,
					trunc(pr.Title, titleW),
					trunc(pr.HeadRefName, branchW),
					status,
					badgeANSI,
					ago,
				)
			} else {
				rowFmt := fmt.Sprintf("  %%s  %%-%ds  \033[36m%%-%ds\033[0m  %%-10s  %%s\n", titleW, branchW)
				fmt.Fprintf(&b, rowFmt,
					idCell,
					trunc(pr.Title, titleW),
					trunc(pr.HeadRefName, branchW),
					status,
					ago,
				)
			}
		}
	}
	return b.String()
}

func fitPRTitleAndBranch(avail int) (titleW, branchW int) {
	if avail <= 8 {
		return maxInt(1, avail/2), maxInt(1, avail-avail/2)
	}
	branchW = minInt(18, maxInt(8, avail/3))
	titleW = minInt(42, avail-branchW)
	if titleW < 8 {
		titleW = maxInt(4, avail/2)
		branchW = maxInt(4, avail-titleW)
	}
	return titleW, branchW
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func detectPRBoardWidth() int {
	if info, err := os.Stdout.Stat(); err == nil && (info.Mode()&os.ModeCharDevice) != 0 {
		cmd := exec.Command("stty", "size")
		cmd.Stdin = os.Stdout
		if out, err := cmd.Output(); err == nil {
			fields := strings.Fields(string(out))
			if len(fields) == 2 {
				if cols, err := strconv.Atoi(fields[1]); err == nil && cols >= 20 {
					return cols
				}
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("COLUMNS")); v != "" {
		if cols, err := strconv.Atoi(v); err == nil && cols >= 20 {
			return cols
		}
	}
	return 80
}

// RunPRBoard runs the live PR dashboard loop (or once if once=true).
// If repos is empty and detectRepos is non-nil, it re-probes on each refresh
// so greenfield repos appear automatically once a GitHub remote is configured.
func RunPRBoard(repos []string, detectRepos func() []string, interval time.Duration, once bool, out io.Writer, fetcher PRFetcher) {
	useDefaultFetcher := fetcher == nil
	if interval <= 0 {
		interval = DefaultPRsPoll
	}

	if !once {
		_, _ = fmt.Fprint(out, "\033[?1049h\033[?25l")
		defer fmt.Fprint(out, "\033[?25h\033[?1049l")
	}

	lastPRs := make(map[string][]PRItem)
	renderOnce := func(force bool) {
		currentRepos := repos
		if len(currentRepos) == 0 && detectRepos != nil {
			currentRepos = detectRepos()
		}
		workdir, _ := os.Getwd()
		ctx := context.Background()
		if force {
			ctx = WithGHForceRefresh(ctx)
		}
		var results []RepoPRs
		for _, repo := range currentRepos {
			var prs []PRItem
			var err error
			if useDefaultFetcher {
				prs, err = defaultPRFetcherWithContext(ctx, repo)
			} else {
				prs, err = fetcher(repo)
			}
			if err == nil {
				prs = EnrichPRsWithTelemetry(workdir, prs)
				lastPRs[repo] = prs
			}
			res := RepoPRs{Repo: repo, PRs: prs}
			if st, blocked := CurrentGHRateLimitStatus(""); blocked {
				res.RateLimitResetAt = st.ResetAt
			}
			if err != nil {
				var isRLErr bool
				if rlErr, ok := IsGHRateLimitError(err); ok {
					res.RateLimitResetAt = rlErr.ResetAt
					isRLErr = true
				}
				if prev, ok := lastPRs[repo]; ok && len(prev) > 0 && (!res.RateLimitResetAt.IsZero() || isRLErr) {
					res.PRs = prev
				} else {
					res.Err = err.Error()
				}
			}
			results = append(results, res)
		}
		if !once {
			_, _ = fmt.Fprint(out, "\033[H\033[2J")
		}
		_, _ = fmt.Fprint(out, RenderPRBoardWithWidth(results, time.Now(), detectPRBoardWidth()))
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

func osc8(url, text string) string {
	if url == "" {
		return text
	}
	return fmt.Sprintf("\033]8;;%s\033\\%s\033]8;;\033\\", url, text)
}

func trunc(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

func shortAgo(now, then time.Time) string {
	if then.IsZero() {
		return "—"
	}
	d := now.Sub(then)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// startKeyReader reads single keypresses on stdin without blocking the main loop.
// If stdin is not a terminal (EOF), it simply exits quietly.
func startKeyReader() <-chan byte {
	ch := make(chan byte, 4)
	go func() {
		buf := make([]byte, 1)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil || n == 0 {
				return
			}
			select {
			case ch <- buf[0]:
			default:
			}
		}
	}()
	return ch
}
