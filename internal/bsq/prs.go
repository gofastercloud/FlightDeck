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
	openPRs, err := fetchGHJSONList[PRItem](
		"pr", "list", "-R", repo, "--state", "open",
		"--json", "number,title,url,headRefName,headRefOid,baseRefName,mergeStateStatus,statusCheckRollup,files,reviewDecision,isDraft,state,updatedAt",
	)
	if err != nil {
		return nil, err
	}
	mergedPRs, err := fetchGHJSONList[PRItem](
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
	client := NewGHClient(cfg.APIBaseURL, NewGHAppTokenSource(cfg).For("cos", repo), cfg.HTTPClient)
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
		if _, ok := seen[pr.Number]; !ok {
			seen[pr.Number] = struct{}{}
			openPRs = append(openPRs, pr)
		}
	}
	return openPRs
}

func fetchGHJSONList[T any](args ...string) ([]T, error) {
	out, err := RunGHOutput(context.Background(), GHExecOptions{}, args...)
	if err != nil {
		return nil, err
	}
	var items []T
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

var bsqTaskTrailerRe = regexp.MustCompile(`(?m)^BSQ-Task:\s*([a-zA-Z0-9._-]+)\s*$`)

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
	out := append([]PRItem(nil), prs...)
	for i := range out {
		pr := &out[i]
		var taskID string
		if item, ok := matchPRToMQItem(*pr, mqByPR, mqByBranch); ok {
			pr.MQBadge = mqStateBadges[item.State]
			taskID = item.TaskID
		}
		if taskID == "" {
			if m := bsqTaskTrailerRe.FindStringSubmatch(pr.Body); len(m) == 2 {
				taskID = strings.TrimSpace(m[1])
			}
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
	isNewer := func(cand, cur CriticVerdict) bool {
		if cand.Attempt != cur.Attempt {
			return cand.Attempt > cur.Attempt
		}
		return cand.CreatedAt.After(cur.CreatedAt)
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
		if json.Unmarshal(raw, &v) != nil || v.TaskID == "" || (v.Verdict != VerdictPass && v.Verdict != VerdictFail) {
			continue
		}
		if prev, ok := byTask[v.TaskID]; !ok || isNewer(v, prev) {
			byTask[v.TaskID] = v
		}
		if sha := strings.ToLower(strings.TrimSpace(v.HeadSHA)); sha != "" {
			if prev, ok := bySHA[sha]; !ok || isNewer(v, prev) {
				bySHA[sha] = v
			}
		}
	}
	return byTask, bySHA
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
	prSHA, vSHA := strings.TrimSpace(headRefOid), strings.TrimSpace(v.HeadSHA)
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

var mqStateBadges = map[MQState]string{
	MQStateQueued:      "MQ:QUEUED",
	MQStatePrecheck:    "MQ:PRECHECK",
	MQStateBatchVerify: "MQ:BATCH",
	MQStateBisecting:   "MQ:BISECT",
	MQStateLanding:     "MQ:LANDING",
	MQStateEjected:     "MQ:EJECTED",
	MQStateMerged:      "MQ:MERGED",
}

var badgeANSIWrap = map[string]string{
	"CRITIC:PASS":  "\033[32m",
	"CRITIC:FAIL":  "\033[31m",
	"MQ:EJECTED":   "\033[31m",
	"CRITIC:STALE": "\033[33m",
	"MQ:BISECT":    "\033[33m",
	"MQ:MERGED":    "\033[35m",
	"MQ:QUEUED":    "\033[36m",
	"MQ:PRECHECK":  "\033[36m",
	"MQ:BATCH":     "\033[36m",
	"MQ:LANDING":   "\033[36m",
}

func colourBadge(badge, text string) string {
	if prefix, ok := badgeANSIWrap[badge]; ok {
		return prefix + text + "\033[0m"
	}
	return text
}

func formatPRBadgesForWidth(pr PRItem, avail int) (badgePlain, badgeANSI string) {
	var parts, ansiParts []string
	for _, b := range []string{pr.CriticBadge, pr.MQBadge} {
		if b != "" {
			parts = append(parts, b)
			ansiParts = append(ansiParts, colourBadge(b, b))
		}
	}
	if len(parts) == 0 {
		return "", ""
	}
	if full := strings.Join(parts, " "); avail-(2+len([]rune(full))) >= 16 {
		return full, strings.Join(ansiParts, " ")
	}
	var compactParts, compactANSI []string
	for _, p := range parts {
		cp := strings.NewReplacer("CRITIC:", "C:", "MQ:", "M:").Replace(p)
		compactParts = append(compactParts, cp)
		compactANSI = append(compactANSI, colourBadge(p, cp))
	}
	if compact := strings.Join(compactParts, " "); avail-(2+len([]rune(compact))) >= 12 {
		return compact, strings.Join(compactANSI, " ")
	}
	return "", ""
}

func isRecentlyMerged(pr PRItem, now time.Time) bool {
	return strings.EqualFold(pr.State, "MERGED") && !pr.MergedAt.IsZero() && now.Sub(pr.MergedAt) <= mergedPRRetention
}

// DetectRepos resolves repos from args -> BSQ_REPOS (fallback AGY_REPOS) -> `gh repo view`.
func DetectRepos(args []string) []string {
	if len(args) > 0 {
		return args
	}
	for _, key := range []string{"BSQ_REPOS", "AGY_REPOS"} {
		if env := LookupEnv(nil, key); env != "" {
			return strings.Fields(env)
		}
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
		if r = strings.TrimSpace(r); r != "" {
			seen[r] = struct{}{}
		}
	}
	for _, r := range explicit {
		add(r)
	}
	if p := strings.TrimSpace(project); p != "" {
		opts.Project = p
		for _, s := range DiscoverFleet(opts).Sessions {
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
	renderBoardHeader(&b, fmt.Sprintf("OPEN PULL REQUESTS (%d)", total), now, width, rateLimitReset)
	if len(results) == 0 {
		b.WriteString(trunc("No repo configured. Pass owner/repo args or set BSQ_REPOS.", width) + "\n")
		return b.String()
	}

	for _, r := range results {
		if renderRepoSectionStatus(&b, r.Repo, r.Err, r.RateLimitResetAt, len(r.PRs) == 0, width) {
			continue
		}
		var visible []PRItem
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
			idWidth := max(6, idRunes)
			idCell := osc8(pr.URL, idText) + strings.Repeat(" ", idWidth-idRunes)

			if strings.EqualFold(pr.State, "MERGED") {
				ago := shortAgo(now, pr.MergedAt)
				approval := MergeApprovalLabel(pr)
				fixed := 2 + idWidth + 2 + 2 + 2 + len("MERGED") + 2 + len([]rune(ago)) + 4 + len([]rune(approval))
				if width-fixed < 16 && len([]rune(approval)) > 8 {
					approval = trunc(approval, max(8, width-(fixed-len([]rune(approval))+16)))
					fixed = 2 + idWidth + 2 + 2 + 2 + len("MERGED") + 2 + len([]rune(ago)) + 4 + len([]rune(approval))
				}
				titleW, branchW := fitPRTitleAndBranch(width - fixed)
				fmt.Fprintf(&b, fmt.Sprintf("  %%s  %%-%ds  \033[36m%%-%ds\033[0m  \033[35m%%s\033[0m  %%s  \033[90m(%%s)\033[0m\n", titleW, branchW),
					idCell, trunc(pr.Title, titleW), trunc(pr.HeadRefName, branchW), "MERGED", ago, approval)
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
				fmt.Fprintf(&b, fmt.Sprintf("  %%s  %%-%ds  \033[36m%%-%ds\033[0m  %%-10s  %%s  %%s\n", titleW, branchW),
					idCell, trunc(pr.Title, titleW), trunc(pr.HeadRefName, branchW), status, badgeANSI, ago)
			} else {
				fmt.Fprintf(&b, fmt.Sprintf("  %%s  %%-%ds  \033[36m%%-%ds\033[0m  %%-10s  %%s\n", titleW, branchW),
					idCell, trunc(pr.Title, titleW), trunc(pr.HeadRefName, branchW), status, ago)
			}
		}
	}
	return b.String()
}

func renderBoardHeader(b *strings.Builder, titlePlain string, now time.Time, width int, rateLimitReset time.Time) {
	hintPlain := "  (Cmd+Click #ID • press r to refresh)"
	timePlain := fmt.Sprintf("  •  %s", now.Format("15:04:05"))
	switch {
	case len([]rune(titlePlain))+len([]rune(hintPlain))+len([]rune(timePlain)) <= width:
		fmt.Fprintf(b, "\033[1;36m%s\033[0m\033[90m%s\033[0m%s\n", titlePlain, hintPlain, timePlain)
	case len([]rune(titlePlain))+len([]rune(timePlain)) <= width:
		fmt.Fprintf(b, "\033[1;36m%s\033[0m%s\n", titlePlain, timePlain)
	default:
		fmt.Fprintf(b, "\033[1;36m%s\033[0m\n", trunc(titlePlain+timePlain, width))
	}
	b.WriteString("\033[90m" + strings.Repeat("─", min(width, 100)) + "\033[0m\n")
	if !rateLimitReset.IsZero() {
		fmt.Fprintf(b, "\033[33m%s\033[0m\n", trunc(FormatRateLimitStatus(rateLimitReset), width))
	}
}

func renderRepoSectionStatus(b *strings.Builder, repo, errMsg string, rateLimitReset time.Time, noItems bool, width int) bool {
	fmt.Fprintf(b, "\n\033[1m[%s]\033[0m\n", trunc(repo, max(1, width-2)))
	if errMsg != "" && noItems {
		if !rateLimitReset.IsZero() {
			fmt.Fprintf(b, "  \033[33m%s\033[0m\n", trunc(FormatRateLimitStatus(rateLimitReset), max(1, width-2)))
		} else {
			fmt.Fprintf(b, "  \033[31mError:\033[0m %s\n", trunc(errMsg, max(1, width-9)))
		}
		return true
	}
	return false
}

func fitPRTitleAndBranch(avail int) (titleW, branchW int) {
	if avail <= 8 {
		return max(1, avail/2), max(1, avail-avail/2)
	}
	branchW = min(18, max(8, avail/3))
	titleW = min(42, avail-branchW)
	if titleW < 8 {
		titleW = max(4, avail/2)
		branchW = max(4, avail-titleW)
	}
	return titleW, branchW
}

func detectBoardSize() (width, height int) {
	width, height = 80, 24
	if info, err := os.Stdout.Stat(); err == nil && (info.Mode()&os.ModeCharDevice) != 0 {
		cmd := exec.Command("stty", "size")
		cmd.Stdin = os.Stdout
		if out, err := cmd.Output(); err == nil {
			if fields := strings.Fields(string(out)); len(fields) == 2 {
				if rows, err := strconv.Atoi(fields[0]); err == nil && rows >= 6 {
					height = rows
				}
				if cols, err := strconv.Atoi(fields[1]); err == nil && cols >= 20 {
					width = cols
				}
				return width, height
			}
		}
	}
	if v := strings.TrimSpace(os.Getenv("COLUMNS")); v != "" {
		if cols, err := strconv.Atoi(v); err == nil && cols >= 20 {
			width = cols
		}
	}
	if v := strings.TrimSpace(os.Getenv("LINES")); v != "" {
		if rows, err := strconv.Atoi(v); err == nil && rows >= 6 {
			height = rows
		}
	}
	return width, height
}

func runRepoBoardLoop[Item any, Res any](
	repos []string,
	detectRepos func() []string,
	dedupeRepos bool,
	interval, defaultInterval time.Duration,
	once bool,
	out io.Writer,
	fetch func(ctx context.Context, repo string) ([]Item, error),
	enrich func([]Item) []Item,
	makeRes func(repo string, items []Item, errMsg string, rlReset time.Time) Res,
	render func([]Res, time.Time, int) string,
) {
	if interval <= 0 {
		interval = defaultInterval
	}
	if !once {
		_, _ = fmt.Fprint(out, "\033[?1049h\033[?25l")
		defer fmt.Fprint(out, "\033[?25h\033[?1049l")
	}

	lastItems := make(map[string][]Item)
	renderOnce := func(force bool) {
		currentRepos := repos
		if len(currentRepos) == 0 && detectRepos != nil {
			currentRepos = detectRepos()
		}
		if dedupeRepos {
			currentRepos = deduplicateRepoList(currentRepos)
		}
		ctx := context.Background()
		if force {
			ctx = WithGHForceRefresh(ctx)
		}
		var results []Res
		for _, repo := range currentRepos {
			items, err := fetch(ctx, repo)
			if err == nil {
				if enrich != nil {
					items = enrich(items)
				}
				lastItems[repo] = items
			}
			var rlReset time.Time
			if st, blocked := CurrentGHRateLimitStatus(""); blocked {
				rlReset = st.ResetAt
			}
			var errMsg string
			if err != nil {
				var isRLErr bool
				if rlErr, ok := IsGHRateLimitError(err); ok {
					rlReset = rlErr.ResetAt
					isRLErr = true
				}
				if prev, ok := lastItems[repo]; ok && len(prev) > 0 && (!rlReset.IsZero() || isRLErr) {
					items = prev
				} else {
					errMsg = err.Error()
				}
			}
			results = append(results, makeRes(repo, items, errMsg, rlReset))
		}
		if !once {
			_, _ = fmt.Fprint(out, "\033[H\033[2J")
		}
		width, _ := detectBoardSize()
		_, _ = fmt.Fprint(out, render(results, time.Now(), width))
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

// RunPRBoard runs the live PR dashboard loop (or once if once=true).
// If repos is empty and detectRepos is non-nil, it re-probes on each refresh
// so greenfield repos appear automatically once a GitHub remote is configured.
func RunPRBoard(repos []string, detectRepos func() []string, interval time.Duration, once bool, out io.Writer, fetcher PRFetcher) {
	workdir, _ := os.Getwd()
	runRepoBoardLoop(
		repos, detectRepos, false, interval, DefaultPRsPoll, once, out,
		func(ctx context.Context, repo string) ([]PRItem, error) {
			if fetcher == nil {
				return defaultPRFetcherWithContext(ctx, repo)
			}
			return fetcher(repo)
		},
		func(prs []PRItem) []PRItem { return EnrichPRsWithTelemetry(workdir, prs) },
		func(repo string, items []PRItem, errMsg string, rlReset time.Time) RepoPRs {
			return RepoPRs{Repo: repo, PRs: items, Err: errMsg, RateLimitResetAt: rlReset}
		},
		RenderPRBoardWithWidth,
	)
}

func osc8(url, text string) string {
	if url == "" {
		return text
	}
	return fmt.Sprintf("\033]8;;%s\033\\%s\033]8;;\033\\", url, text)
}

func trunc(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-1]) + "…"
}

func shortAgo(now, then time.Time) string {
	if then.IsZero() {
		return "—"
	}
	d := max(0, now.Sub(then))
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
