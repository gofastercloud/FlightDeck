package dash

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/roles"
)

const (
	ansiReset   = "\033[0m"
	ansiBold    = "\033[1m"
	ansiDim     = "\033[2m"
	ansiRed     = "\033[31m"
	ansiGreen   = "\033[32m"
	ansiYellow  = "\033[33m"
	ansiBlue    = "\033[34m"
	ansiMagenta = "\033[35m"
	ansiCyan    = "\033[36m"
	ansiGrey    = "\033[90m"

	maxKilledAgentRows          = 3
	highContextWarnTokens int64 = 150_000
	highContextCritTokens int64 = 200_000
)

var sparkBlocks = []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}

// RenderOptions configures terminal layout for Render.
type RenderOptions struct {
	Session           string
	Width             int
	Height            int
	BlinktActive      bool
	YOLO              bool
	ContextWarnTokens int64
	ContextCritTokens int64
	WorktreeCount     int
	LocalBranchCount  int
}

func resolveContextThresholds(opts RenderOptions) (warn, crit int64) {
	warn, crit = highContextWarnTokens, highContextCritTokens
	if opts.ContextWarnTokens > 0 {
		warn = opts.ContextWarnTokens
	}
	if opts.ContextCritTokens > 0 {
		crit = opts.ContextCritTokens
	}
	return warn, crit
}

// Render formats a Snapshot as a clean ANSI dashboard string.
func Render(s Snapshot, opts RenderOptions) string {
	w := opts.Width
	if w <= 0 {
		w = 80
	} else if w < 30 {
		w = 30
	}

	switch {
	case w >= 100:
		return renderWide(s, opts, w)
	case w >= 76:
		return renderMedium(s, opts, w)
	default:
		return renderNarrow(s, opts, w)
	}
}

func formatBlinktBadge(active bool) string {
	if active {
		return ansiGreen + "● blinkt" + ansiReset
	}
	return ansiGrey + "blinkt:off" + ansiReset
}

func resolveWorktreeBranchCounts(s Snapshot, opts RenderOptions) (int, int) {
	wt, br := opts.WorktreeCount, opts.LocalBranchCount
	if wt == 0 {
		wt = s.WorktreeCount
	}
	if br == 0 {
		br = s.LocalBranchCount
	}
	return wt, br
}

func dividerLine(w int) string {
	return ansiGrey + strings.Repeat("─", w) + ansiReset + "\n"
}

func resolveSessionTitle(session string) string {
	if session != "" {
		return session
	}
	return "BorderSquirrel"
}

func headerBadges(s Snapshot, opts RenderOptions) (string, int) {
	var badges string
	vis := 0
	if opts.YOLO {
		badges += " " + ansiBold + ansiRed + "[YOLO]" + ansiReset
		vis += 7
	}
	if stalled := countStalledAgents(s); stalled > 0 {
		tag := fmt.Sprintf("[STALLED:%d]", stalled)
		badges += " " + ansiBold + ansiRed + tag + ansiReset
		vis += 1 + len(tag)
	}
	return badges, vis
}

func renderHeaderLine(s Snapshot, opts RenderOptions, maxW int) string {
	title := resolveSessionTitle(opts.Session)
	if opts.YOLO && maxW < 45 {
		title = truncate(title, max(4, maxW-18))
	}
	badges, _ := headerBadges(s, opts)
	var b strings.Builder
	fmt.Fprintf(&b, "%s%sAGENTS%s  %s%s%s", ansiBold, ansiCyan, ansiReset, ansiBold, title, ansiReset)
	if badges != "" {
		b.WriteString(" " + badges)
	}
	if s.SwarmTitle != "" {
		fmt.Fprintf(&b, "  %s[%s]%s", ansiMagenta, truncate(s.SwarmTitle, 24), ansiReset)
	}
	fmt.Fprintf(&b, "  •  %s  •  %s", formatBlinktBadge(opts.BlinktActive), s.GeneratedAt.Format("15:04:05"))
	if wtCount, brCount := resolveWorktreeBranchCounts(s, opts); wtCount > 0 || brCount > 0 {
		fmt.Fprintf(&b, "  •  %swt:%d br:%d%s", ansiDim, wtCount, brCount, ansiReset)
	}
	return ClipVisible(b.String(), maxW)
}

func computeStats(s Snapshot) (totalTok int64, cachePct int, extStr string) {
	totalTok = TotalTokens(s.TotalInput, s.TotalCacheRead, s.TotalOutput)
	cachePct = CacheHitPct(s.TotalInput, s.TotalCacheRead)
	if s.ExternalSessions > 0 {
		if s.ExternalActive > 0 {
			extStr = fmt.Sprintf("  %s(+%d ext, %d act)%s", ansiDim, s.ExternalSessions, s.ExternalActive, ansiReset)
		} else {
			extStr = fmt.Sprintf("  %s(+%d ext)%s", ansiDim, s.ExternalSessions, ansiReset)
		}
	}
	return totalTok, cachePct, extStr
}

func hasCTOAgent(agents []AgentSummary) bool {
	for _, a := range agents {
		if a.Role == "cto" {
			return true
		}
	}
	return false
}

func agentDisplayName(a AgentSummary, hasCTO bool) string {
	if hasCTO && a.Role == "worker" {
		return "  " + a.Name
	}
	return a.Name
}

func classifyAgentBadge(a AgentSummary, session string) roles.Badge {
	lowerRole := strings.ToLower(strings.TrimSpace(a.Role))
	if (lowerRole == "chief" || lowerRole == "cos" || lowerRole == "orchestrator" || lowerRole == "pm") &&
		strings.HasPrefix(strings.ToUpper(strings.TrimSpace(session)), "BS-PM-") {
		return roles.Classify(session, a.Role, a.Acorn)
	}
	return roles.Classify(a.Name, a.Role, a.Acorn)
}

func renderAgentNameCell(a AgentSummary, b roles.Badge, hasCTO bool, width int) string {
	return PadVisible(roles.FormatNameANSI(b, truncate(agentDisplayName(a, hasCTO), width)), width)
}

func renderAgentRoleCell(b roles.Badge, width int) string {
	return PadVisible(roles.FormatBadgeANSI(b), width)
}

func countStalledAgents(s Snapshot) int {
	count := 0
	for _, a := range s.Agents {
		if a.State == StateStalled {
			count++
		}
	}
	return max(count, s.StalledWorkers)
}

func formatWorkersCount(active, waiting, stalled, total int) string {
	var parts string
	if waiting > 0 {
		parts += fmt.Sprintf(" · %s%d waiting%s", ansiYellow, waiting, ansiReset)
	}
	if stalled > 0 {
		parts += fmt.Sprintf(" · %s%d stalled%s", ansiRed+ansiBold, stalled, ansiReset)
	}
	return fmt.Sprintf("%s%d working%s%s / %d total", ansiCyan+ansiBold, active, ansiReset, parts, total)
}

func selectVisibleAgents(agents []AgentSummary, maxKilled int) (visible []AgentSummary, hiddenKilled int) {
	maxKilled = max(0, maxKilled)
	type indexedAgent struct {
		idx   int
		agent AgentSummary
	}
	var killed []indexedAgent
	for i, a := range agents {
		if a.State == StateKilled {
			killed = append(killed, indexedAgent{idx: i, agent: a})
		} else {
			visible = append(visible, a)
		}
	}
	if len(killed) <= maxKilled {
		for _, k := range killed {
			visible = append(visible, k.agent)
		}
		return visible, 0
	}
	hiddenKilled = len(killed) - maxKilled
	if maxKilled == 0 {
		return visible, hiddenKilled
	}
	sort.Slice(killed, func(i, j int) bool {
		ti, tj := killed[i].agent.LastActivity, killed[j].agent.LastActivity
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return killed[i].idx < killed[j].idx
	})
	kept := killed[:maxKilled]
	sort.Slice(kept, func(i, j int) bool { return kept[i].idx < kept[j].idx })
	for _, k := range kept {
		visible = append(visible, k.agent)
	}
	return visible, hiddenKilled
}

func contextWarningColor(a AgentSummary) string {
	return contextWarningColorWithThresholds(a, highContextWarnTokens, highContextCritTokens)
}

func contextWarningColorWithThresholds(a AgentSummary, warn, crit int64) string {
	if a.State == StateKilled {
		return ""
	}
	if a.LastContextTokens >= crit {
		return ansiRed
	}
	if a.LastContextTokens >= warn {
		return ansiYellow
	}
	return ""
}

func formatContextTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%dk", n/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func renderAgentTokens(a AgentSummary, width int) string {
	return renderAgentTokensWithOpts(a, width, RenderOptions{})
}

func renderAgentTokensWithOpts(a AgentSummary, width int, opts RenderOptions) string {
	warn, crit := resolveContextThresholds(opts)
	tok := fmt.Sprintf("%*s", width, formatTokens(TotalTokens(a.InputTokens, a.CacheReadTokens, a.OutputTokens)))
	if col := contextWarningColorWithThresholds(a, warn, crit); col != "" {
		return col + tok + ansiReset
	}
	return tok
}

func isChiefRepoEdit(a AgentSummary) bool {
	return a.Role == "chief" && a.RepoEdits > 0
}

func isInheritBuilder(a AgentSummary) bool {
	return a.Role == "worker" && a.State != StateKilled && a.State != StateIdle && strings.EqualFold(a.WorkspaceMode, "inherit")
}

func renderAgentAction(a AgentSummary, width int) string {
	return renderAgentActionAt(a, width, time.Now())
}

func renderAgentActionAt(a AgentSummary, width int, now time.Time) string {
	text := agentActionTextAt(a, now)
	var badges []string
	if isChiefRepoEdit(a) {
		badges = append(badges, ansiRed+"[!edit]"+ansiReset)
	}
	if isInheritBuilder(a) {
		badges = append(badges, ansiDim+ansiYellow+"[inherit]"+ansiReset)
	}
	if col := contextWarningColor(a); col != "" {
		badges = append(badges, col+fmt.Sprintf("[ctx %s]", formatContextTokens(a.LastContextTokens))+ansiReset)
	}
	if len(badges) > 0 {
		text = strings.Join(badges, " ") + " " + text
	}
	return PadVisible(text, width)
}

func agentActionText(a AgentSummary) string {
	return agentActionTextAt(a, time.Now())
}

func agentActionTextAt(a AgentSummary, now time.Time) string {
	action := a.LastAction
	if a.State == StateBgCmd {
		desc := strings.TrimSpace(a.BgCmdDesc)
		if desc == "" {
			desc = action
		}
		if desc == "" {
			desc = "bg-cmd"
		}
		action = desc
		if !a.BgCmdSince.IsZero() && !now.IsZero() {
			action = fmt.Sprintf("[%s] %s", formatAge(now, a.BgCmdSince), desc)
		}
	} else if a.State != StateWorking {
		if a.Task != "" {
			action = a.Task
		} else if a.Role != "chief" && a.LastBoardPost != "" {
			action = a.LastBoardPost
		}
	}
	if action == "" {
		action = "—"
	}
	if a.UnreadBoard > 0 {
		action = fmt.Sprintf("[*%d] %s", a.UnreadBoard, action)
	}
	return action
}

func renderAgentCtxCell(a AgentSummary, opts RenderOptions, width int) string {
	if a.LastContextTokens <= 0 {
		return fmt.Sprintf("%s%*s%s", ansiDim, width, "—", ansiReset)
	}
	warn, crit := resolveContextThresholds(opts)
	pct := max(0, int((a.LastContextTokens*100)/crit))
	s := fmt.Sprintf("%*s", width, fmt.Sprintf("%d%%", pct))
	if col := contextWarningColorWithThresholds(a, warn, crit); col != "" {
		return col + s + ansiReset
	}
	return s
}

func renderAgentSparkCell(a AgentSummary, width int) string {
	if width <= 0 {
		return ""
	}
	buckets := a.ActivityBuckets
	if len(buckets) > width {
		buckets = buckets[len(buckets)-width:]
	}
	if spark := renderSparkline(buckets); spark != "" {
		return PadVisible(ansiCyan+spark+ansiReset, width)
	}
	return fmt.Sprintf("%s%*s%s", ansiDim, width, "—", ansiReset)
}

func renderHeaderColumn(s Snapshot, opts RenderOptions, maxW int) []string {
	title := resolveSessionTitle(opts.Session)
	badges, badgeVis := headerBadges(s, opts)
	if maxTitle := maxW - 8 - badgeVis; maxTitle > 0 && utf8.RuneCountInString(title) > maxTitle {
		title = truncate(title, max(4, maxTitle))
	}
	lines := []string{
		ClipVisible(fmt.Sprintf("%s%sAGENTS%s  %s%s%s%s", ansiBold, ansiCyan, ansiReset, ansiBold, title, ansiReset, badges), maxW),
		ClipVisible(fmt.Sprintf("%s  •  %s", formatBlinktBadge(opts.BlinktActive), s.GeneratedAt.Format("15:04:05")), maxW),
	}
	if wtCount, brCount := resolveWorktreeBranchCounts(s, opts); wtCount > 0 || brCount > 0 {
		lines = append(lines, ClipVisible(fmt.Sprintf("%swt:%d br:%d%s", ansiDim, wtCount, brCount, ansiReset), maxW))
	}
	if s.SwarmTitle != "" {
		lines = append(lines, ClipVisible(fmt.Sprintf("%s[%s]%s", ansiMagenta, truncate(s.SwarmTitle, max(8, maxW-2)), ansiReset), maxW))
	}
	if s.SwarmGoal != "" {
		lines = append(lines, ClipVisible(fmt.Sprintf("%sGoal: %s%s", ansiDim, truncate(s.SwarmGoal, max(8, maxW-6)), ansiReset), maxW))
	}
	return lines
}

func renderToolsTokensLine(tools int, totalTok int64) string {
	return fmt.Sprintf("%sTools:%s %d   %sTokens:%s %s", ansiDim, ansiReset, tools, ansiDim, ansiReset, formatTokens(totalTok))
}

func renderSummaryExtras(s Snapshot, maxW int) []string {
	var lines []string
	if s.CriticStats != nil && s.CriticStats.Total > 0 {
		lines = append(lines, renderCriticIndicator(s.CriticStats, maxW))
	}
	if s.MergeQueue != nil && s.MergeQueue.Total > 0 {
		lines = append(lines, renderMergeQueueStrip(s.MergeQueue, maxW)...)
	}
	if s.CacheRegressionAlert != nil {
		lines = append(lines, renderCacheRegressionLine(s.CacheRegressionAlert, maxW))
	}
	return lines
}

func renderAgentSummaryLines(s Snapshot, maxW int) []string {
	totalTok, cachePct, extStr := computeStats(s)
	buckets := s.ActivityBuckets
	if maxSpark := maxW - 16; maxSpark > 0 && len(buckets) > maxSpark {
		buckets = buckets[len(buckets)-maxSpark:]
	}
	lines := []string{
		ClipVisible(fmt.Sprintf("%sWorkers:%s %s%s", ansiDim, ansiReset, formatWorkersCount(s.ActiveWorkers, s.WaitingWorkers, countStalledAgents(s), s.TotalWorkers), extStr), maxW),
		ClipVisible(renderToolsTokensLine(s.TotalToolCalls, totalTok), maxW),
		ClipVisible(fmt.Sprintf("%sCache:%s          %s %d%%", ansiDim, ansiReset, renderBar(cachePct, 14), cachePct), maxW),
		ClipVisible(fmt.Sprintf("%sActivity (10m):%s %s%s%s", ansiDim, ansiReset, ansiCyan, renderSparkline(buckets), ansiReset), maxW),
	}
	return append(lines, renderSummaryExtras(s, maxW)...)
}

func renderCacheRegressionLine(a *CacheRegressionAlert, maxW int) string {
	agent := a.Agent
	if agent == "" {
		agent = "agent"
	}
	line := fmt.Sprintf("%s%sCache Alert:%s    %s%s: %s%s",
		ansiRed, ansiBold, ansiReset, ansiYellow, agent, a.Reason, ansiReset)
	return ClipVisible(line, maxW)
}

type rosterLayout struct {
	nameW     int
	roleW     int
	tokW      int
	ageW      int
	actionW   int
	showModel bool
	showTools bool
	showCtx   bool
	showSpark bool
}

func resolveRosterLayout(w int) rosterLayout {
	switch {
	case w >= 116:
		return rosterLayout{nameW: 16, roleW: 12, tokW: 6, ageW: 4, actionW: max(12, w-89), showModel: true, showTools: true, showCtx: true, showSpark: true}
	case w >= 100:
		return rosterLayout{nameW: 15, roleW: 12, tokW: 6, ageW: 4, actionW: max(12, w-71), showModel: true, showCtx: true}
	case w >= 84:
		return rosterLayout{nameW: 15, roleW: 12, tokW: 7, ageW: 5, actionW: max(12, w-73), showModel: true, showTools: true}
	default:
		return rosterLayout{nameW: 12, roleW: 8, tokW: 6, ageW: 4, actionW: max(16, w-46)}
	}
}

func renderAgentRoster(s Snapshot, opts RenderOptions, w int) []string {
	if len(s.Agents) == 0 {
		return []string{ClipVisible(ansiDim+"  Waiting for Chief of Staff / local /swarm activity..."+ansiReset, w)}
	}
	hasCTO := hasCTOAgent(s.Agents)
	visibleAgents, hiddenKilled := selectVisibleAgents(s.Agents, maxKilledAgentRows)
	cfg := resolveRosterLayout(w)

	optCol := func(show bool, s string) []string {
		if show {
			return []string{s}
		}
		return nil
	}
	joinCols := func(base []string, extra ...[]string) string {
		for _, e := range extra {
			base = append(base, e...)
		}
		return strings.Join(base, " ")
	}
	hdr := joinCols(
		[]string{fmt.Sprintf("%-*s", cfg.nameW, "AGENT"), fmt.Sprintf("%-*s", cfg.roleW, "ROLE"), fmt.Sprintf("%-10s", "STATE")},
		optCol(cfg.showModel, fmt.Sprintf("%-11s", "MODEL")),
		optCol(cfg.showTools, fmt.Sprintf("%5s", "TOOLS")),
		[]string{fmt.Sprintf("%*s", cfg.tokW, "TOKENS")},
		optCol(cfg.showCtx, fmt.Sprintf("%4s", "CTX%")),
		optCol(cfg.showSpark, fmt.Sprintf("%-10s", "ACT")),
		[]string{fmt.Sprintf("%-*s", cfg.actionW, "ACTION"), fmt.Sprintf("%*s", cfg.ageW, "AGE")},
	)
	lines := []string{ClipVisible(ansiDim+hdr+ansiReset, w)}
	for _, a := range visibleAgents {
		b := classifyAgentBadge(a, opts.Session)
		row := joinCols(
			[]string{renderAgentNameCell(a, b, hasCTO, cfg.nameW), renderAgentRoleCell(b, cfg.roleW), renderStateBadge(a.State)},
			optCol(cfg.showModel, fmt.Sprintf("%-11s", truncate(friendlyModel(a.Model), 11))),
			optCol(cfg.showTools, fmt.Sprintf("%5d", a.ToolCalls)),
			[]string{renderAgentTokensWithOpts(a, cfg.tokW, opts)},
			optCol(cfg.showCtx, renderAgentCtxCell(a, opts, 4)),
			optCol(cfg.showSpark, renderAgentSparkCell(a, 10)),
			[]string{renderAgentActionAt(a, cfg.actionW, s.GeneratedAt), fmt.Sprintf("%*s", cfg.ageW, formatAge(s.GeneratedAt, a.LastActivity))},
		)
		lines = append(lines, ClipVisible(row, w))
	}
	if hiddenKilled > 0 {
		lines = append(lines, ClipVisible(fmt.Sprintf("  %s+%d more killed%s", ansiDim, hiddenKilled, ansiReset), w))
	}
	return lines
}

func renderColumns(cols [][]string, widths []int) string {
	rows := 0
	for _, c := range cols {
		rows = max(rows, len(c))
	}
	var b strings.Builder
	sep := ansiGrey + " │ " + ansiReset
	for i := 0; i < rows; i++ {
		for k, col := range cols {
			var cell string
			if i < len(col) {
				cell = col[i]
			}
			if k == len(cols)-1 {
				b.WriteString(ClipVisible(cell, widths[k]))
			} else if len(cols) == 2 && k == 0 && (i >= len(cols[1]) || cols[1][i] == "") {
				b.WriteString(PadVisible(cell, widths[0]) + ansiGrey + " │" + ansiReset)
				break
			} else {
				b.WriteString(PadVisible(cell, widths[k]) + sep)
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func renderThreeColumns(col1, col2, col3 []string, w1, w2, w3 int) string {
	return renderColumns([][]string{col1, col2, col3}, []int{w1, w2, w3})
}

func renderTwoColumns(left, right []string, leftW, rightW int) string {
	return renderColumns([][]string{left, right}, []int{leftW, rightW})
}

func renderRecentEventsLines(events []EventEntry, maxEvents, agentW, summaryMax, maxW int, gap string, includeEmpty bool) []string {
	if len(events) == 0 {
		if !includeEmpty {
			return nil
		}
		return []string{ClipVisible(ansiDim+"RECENT EVENTS"+ansiReset, maxW), ClipVisible(ansiDim+"  (none)"+ansiReset, maxW)}
	}
	if maxEvents > 0 && len(events) > maxEvents {
		events = events[:maxEvents]
	}
	lines := []string{ClipVisible(ansiDim+"RECENT EVENTS"+ansiReset, maxW)}
	for _, ev := range events {
		line := fmt.Sprintf("  %s%s%s%s%s%-*s%s%s%s",
			ansiGrey, ev.Time.Local().Format("15:04:05"), ansiReset, gap,
			ansiCyan, agentW, truncate(ev.Agent, agentW), ansiReset, gap, truncate(ev.Summary, summaryMax))
		lines = append(lines, ClipVisible(line, maxW))
	}
	return lines
}

func renderSwarmBoardLines(s Snapshot, esc *EscalationAlert, maxPosts, agentW, summaryBaseW, maxW int, gap string, includeEmpty bool) []string {
	var lines []string
	if esc != nil {
		lines = append(lines, renderEscalationBanner(esc, maxW))
	}
	if len(s.BoardPosts) == 0 {
		if esc == nil && includeEmpty {
			lines = append(lines, ClipVisible(ansiDim+"SWARM BOARD"+ansiReset, maxW), ClipVisible(ansiDim+"  (no posts)"+ansiReset, maxW))
		}
		return lines
	}
	lines = append(lines, ClipVisible(fmt.Sprintf("%sSWARM BOARD (#%d)%s", ansiDim, s.BoardHead, ansiReset), maxW))
	posts := s.BoardPosts
	if maxPosts > 0 && len(posts) > maxPosts {
		posts = posts[:maxPosts]
	}
	for _, p := range posts {
		seqStr := fmt.Sprintf("%d", p.Seq)
		hhmm := "--:--"
		if !p.Time.IsZero() {
			hhmm = p.Time.Format("15:04")
		}
		summaryMax := max(8, summaryBaseW-(2+1+len(seqStr)+len(gap)+5+len(gap)+agentW+len(gap)))
		line := fmt.Sprintf("  %s#%s%s%s%s%s%s%s%s%-*s%s%s%s",
			ansiMagenta, seqStr, ansiReset, gap, ansiGrey, hhmm, ansiReset, gap,
			ansiCyan, agentW, truncate(p.Agent, agentW), ansiReset, gap, truncate(p.Summary, summaryMax))
		lines = append(lines, ClipVisible(line, maxW))
	}
	return lines
}

func renderWide(s Snapshot, opts RenderOptions, w int) string {
	var b strings.Builder

	var topRows int
	if s.Quota != nil {
		avail := w - 6
		col1W := min(34, max(24, avail*28/100))
		col3W := min(44, max(28, avail*36/100))
		col2W := avail - col1W - col3W
		headerCol, summaryCol, quotaCol := renderHeaderColumn(s, opts, col1W), renderAgentSummaryLines(s, col2W), RenderQuotaLinesCompact(s.Quota, col3W)
		topRows = max(len(headerCol), max(len(summaryCol), len(quotaCol)))
		b.WriteString(renderThreeColumns(headerCol, summaryCol, quotaCol, col1W, col2W, col3W))
	} else {
		col1W := min(42, max(28, (w-3)*38/100))
		col2W := w - 3 - col1W
		headerCol, summaryCol := renderHeaderColumn(s, opts, col1W), renderAgentSummaryLines(s, col2W)
		topRows = max(len(headerCol), len(summaryCol))
		b.WriteString(renderTwoColumns(headerCol, summaryCol, col1W, col2W))
	}
	b.WriteString(dividerLine(w))

	rosterLines := renderAgentRoster(s, opts, w)
	for _, line := range rosterLines {
		b.WriteString(line + "\n")
	}

	esc := activeEscalation(s)
	if len(s.RecentEvents) == 0 && esc == nil && len(s.BoardPosts) == 0 {
		return b.String()
	}

	b.WriteString(dividerLine(w))
	leftBotW := (w - 3) / 2
	rightBotW := w - 3 - leftBotW
	maxEvents := 6
	if opts.Height > 0 {
		maxEvents = min(maxEvents, max(2, opts.Height-(topRows+1+len(rosterLines)+2)))
	}
	eventsCol := renderRecentEventsLines(s.RecentEvents, maxEvents, 12, max(10, leftBotW-25), leftBotW, "  ", true)
	boardCol := renderSwarmBoardLines(s, esc, 5, 10, rightBotW, rightBotW, " ", true)
	b.WriteString(renderTwoColumns(eventsCol, boardCol, leftBotW, rightBotW))
	return b.String()
}

func formatMediumKPILine(active, waiting, stalled, total, tools int, totalTok int64, cachePct int, extStr string, maxW int) string {
	workersCompact := fmt.Sprintf("%s%d working%s/%d", ansiCyan+ansiBold, active, ansiReset, total)
	if waiting > 0 {
		workersCompact = fmt.Sprintf("%s%dw%s·%s%dwait%s/%d", ansiCyan+ansiBold, active, ansiReset, ansiYellow, waiting, ansiReset, total)
	}
	if stalled > 0 {
		workersCompact = fmt.Sprintf("%s·%s%dstall%s", workersCompact, ansiRed+ansiBold, stalled, ansiReset)
	}
	for _, workers := range []string{formatWorkersCount(active, waiting, stalled, total), workersCompact} {
		for _, gap := range []string{"   ", "  ", " "} {
			ext := extStr
			if gap != "   " && ext != "" {
				ext = " " + strings.TrimLeft(ext, " ")
			}
			line := fmt.Sprintf("%sWorkers:%s %s%s%sTools:%s %d%s%sTokens:%s %s%s",
				ansiDim, ansiReset, workers, gap, ansiDim, ansiReset, tools, gap, ansiDim, ansiReset, formatTokens(totalTok), ext)
			if visibleWidth(line) <= maxW {
				return line
			}
		}
	}
	return fmt.Sprintf("%sWorkers:%s %s %sTools:%s %d %sTokens:%s %s %s",
		ansiDim, ansiReset, workersCompact, ansiDim, ansiReset, tools, ansiDim, ansiReset, formatTokens(totalTok), strings.TrimLeft(extStr, " "))
}

func writeGoalLine(b *strings.Builder, goal string, maxLen, maxW int) {
	if goal != "" {
		b.WriteString(ClipVisible(fmt.Sprintf("%sGoal: %s%s", ansiDim, truncate(goal, maxLen), ansiReset), maxW) + "\n")
	}
}

func writeLines(b *strings.Builder, lines []string) {
	for _, line := range lines {
		b.WriteString(line + "\n")
	}
}

func renderMedium(s Snapshot, opts RenderOptions, w int) string {
	var b strings.Builder
	divW := min(w, 96)

	b.WriteString(renderHeaderLine(s, opts, w) + "\n")
	writeGoalLine(&b, s.SwarmGoal, divW-6, w)
	b.WriteString(dividerLine(divW))

	totalTok, cachePct, extStr := computeStats(s)
	b.WriteString(ClipVisible(formatMediumKPILine(s.ActiveWorkers, s.WaitingWorkers, countStalledAgents(s), s.TotalWorkers, s.TotalToolCalls, totalTok, cachePct, extStr, w), w) + "\n")
	b.WriteString(ClipVisible(fmt.Sprintf("%sActivity (10m):%s %s%s%s   %sCache:%s %s %d%%",
		ansiDim, ansiReset, ansiCyan, renderSparkline(s.ActivityBuckets), ansiReset,
		ansiDim, ansiReset, renderBar(cachePct, 14), cachePct), w) + "\n")

	writeLines(&b, renderSummaryExtras(s, w))
	if s.Quota != nil {
		renderQuotaBlock(&b, s.Quota, w)
	}
	b.WriteString(dividerLine(divW))
	writeLines(&b, renderAgentRoster(s, opts, w))

	esc := activeEscalation(s)
	if esc != nil || len(s.BoardPosts) > 0 {
		b.WriteString(dividerLine(divW))
		writeLines(&b, renderSwarmBoardLines(s, esc, 0, 14, divW, w, "  ", false))
	}
	if len(s.RecentEvents) > 0 {
		maxEv := 0
		if len(s.BoardPosts) > 0 {
			maxEv = 4
		}
		b.WriteString(dividerLine(divW))
		writeLines(&b, renderRecentEventsLines(s.RecentEvents, maxEv, 14, max(20, w-28), w, "  ", false))
	}
	return b.String()
}

func renderNarrow(s Snapshot, opts RenderOptions, w int) string {
	var b strings.Builder

	b.WriteString(renderHeaderLine(s, opts, w) + "\n")
	writeGoalLine(&b, s.SwarmGoal, max(10, w-6), w)
	b.WriteString(dividerLine(w))

	totalTok, cachePct, extStr := computeStats(s)
	stalledPart := ""
	if stalled := countStalledAgents(s); stalled > 0 {
		stalledPart = fmt.Sprintf(" · %s%d stalled%s", ansiRed+ansiBold, stalled, ansiReset)
	}
	b.WriteString(ClipVisible(fmt.Sprintf("%sWorkers:%s %s%d active%s%s / %d total%s",
		ansiDim, ansiReset, ansiCyan+ansiBold, s.ActiveWorkers, ansiReset, stalledPart, s.TotalWorkers, extStr), w) + "\n")
	b.WriteString(ClipVisible(renderToolsTokensLine(s.TotalToolCalls, totalTok), w) + "\n")
	b.WriteString(ClipVisible(fmt.Sprintf("%sCache:%s %s %d%%", ansiDim, ansiReset, renderBar(cachePct, 10), cachePct), w) + "\n")
	if s.CacheRegressionAlert != nil {
		b.WriteString(renderCacheRegressionLine(s.CacheRegressionAlert, w) + "\n")
	}
	b.WriteString(ClipVisible(fmt.Sprintf("%sActivity:%s %s%s%s", ansiDim, ansiReset, ansiCyan, renderSparkline(s.ActivityBuckets), ansiReset), w) + "\n")
	if s.Quota != nil {
		writeLines(&b, RenderQuotaLinesCompact(s.Quota, w))
	}
	if esc := activeEscalation(s); esc != nil {
		b.WriteString(renderEscalationBanner(esc, w) + "\n")
	}
	if len(s.Agents) > 0 || len(s.RecentEvents) > 0 {
		b.WriteString(ClipVisible(ansiDim+"(narrow: widen >=76 for agents & events)"+ansiReset, w) + "\n")
	}
	return b.String()
}

func activeEscalation(s Snapshot) *EscalationAlert {
	if s.ActiveEscalation != nil {
		return s.ActiveEscalation
	}
	return DetectActiveEscalation(s.BoardPosts)
}

func renderEscalationBanner(esc *EscalationAlert, maxW int) string {
	if esc == nil {
		return ""
	}
	reason := strings.TrimSpace(esc.Reason)
	if reason == "" {
		reason = "Approval required"
	}
	line := ansiBold + ansiRed + "▲ APPROVAL NEEDED:" + ansiReset + " " + ansiYellow + reason + ansiReset
	if esc.Seq > 0 {
		if agent := strings.TrimSpace(esc.Agent); agent != "" {
			line += ansiDim + fmt.Sprintf(" (#%d %s)", esc.Seq, agent) + ansiReset
		} else {
			line += ansiDim + fmt.Sprintf(" (#%d)", esc.Seq) + ansiReset
		}
	}
	return ClipVisible(line, maxW)
}

var stateBadgeTable = map[AgentState]string{
	StateWorking: ansiBlue + ansiBold + "● WORKING " + ansiReset,
	StateBgCmd:   ansiCyan + ansiBold + "◔ BG-CMD  " + ansiReset,
	StateWaiting: ansiYellow + ansiBold + "◐ WAITING " + ansiReset,
	StateSuspect: ansiYellow + ansiBold + "? SUSPECT " + ansiReset,
	StateStalled: ansiRed + ansiBold + "! STALLED " + ansiReset,
	StateBackoff: ansiMagenta + ansiBold + "◷ BACKOFF " + ansiReset,
	StateBlocked: ansiRed + ansiBold + "✕ BLOCKED " + ansiReset,
	StateKilled:  ansiGrey + "✕ KILLED  " + ansiReset,
	StateError:   ansiRed + ansiBold + "✕ ERROR   " + ansiReset,
}

func renderStateBadge(s AgentState) string {
	if badge, ok := stateBadgeTable[s]; ok {
		return badge
	}
	return ansiGreen + "✓ IDLE    " + ansiReset
}

func renderCriticIndicator(cs *CriticStats, maxW int) string {
	if cs == nil || cs.Total == 0 {
		return ""
	}
	latest := ""
	if cs.LatestTaskID != "" && cs.LatestResult != "" {
		col := ansiGreen
		if cs.LatestResult == "FAIL" {
			col = ansiRed
		}
		latest = fmt.Sprintf("  %slast:%s %s%s%s", ansiDim, cs.LatestTaskID, col, cs.LatestResult, ansiReset)
	}
	return ClipVisible(fmt.Sprintf("%sCritic:%s %s%d pass%s / %s%d fail%s%s",
		ansiDim, ansiReset, ansiGreen, cs.Passed, ansiReset, ansiRed, cs.Failed, ansiReset, latest), maxW)
}

func renderMergeQueueStrip(mq *MergeQueueSummary, maxW int) []string {
	if mq == nil || mq.Total == 0 {
		return nil
	}
	pausedTag := ""
	if mq.Paused {
		pausedTag = " " + ansiYellow + ansiBold + "[PAUSED]" + ansiReset
	}
	line1 := fmt.Sprintf("%sMERGE QUEUE%s%s  %s%d queued%s · %s%d verify%s · %s%d merged%s · %s%d eject%s",
		ansiDim, ansiReset, pausedTag, ansiCyan, mq.Queued, ansiReset, ansiYellow, mq.Verifying, ansiReset, ansiGreen, mq.Merged, ansiReset, ansiRed, mq.Ejected, ansiReset)
	var parts []string
	for i, it := range mq.Items {
		if i >= 4 {
			parts = append(parts, fmt.Sprintf("+%d more", len(mq.Items)-4))
			break
		}
		parts = append(parts, fmt.Sprintf("#%d(%s)", it.PRNumber, strings.ToLower(it.State)))
	}
	return []string{ClipVisible(line1, maxW), ClipVisible("  "+ansiDim+strings.Join(parts, " ")+ansiReset, maxW)}
}

func renderSparkline(buckets []int) string {
	if len(buckets) == 0 {
		return ""
	}
	maxV := 0
	for _, v := range buckets {
		maxV = max(maxV, v)
	}
	var out strings.Builder
	for _, v := range buckets {
		if v <= 0 || maxV == 0 {
			out.WriteRune('·')
			continue
		}
		idx := min(len(sparkBlocks)-1, max(0, (v*(len(sparkBlocks)-1))/maxV))
		out.WriteRune(sparkBlocks[idx])
	}
	return out.String()
}

func renderColoredBar(pct, width int, color string) string {
	pct = min(100, max(0, pct))
	filled := (pct * width) / 100
	return color + strings.Repeat("█", filled) + ansiGrey + strings.Repeat("░", width-filled) + ansiReset
}

func renderBar(pct, width int) string {
	return renderColoredBar(pct, width, ansiGreen)
}

var modelLabels = []struct{ substr, label string }{
	{"orchestrator-neon", "Orch (Neon)"},
	{"orchestrator", "Orchestrator"},
	{"hydrogen-xhigh", "Hydrogen XH"},
	{"hydrogen-high", "Hydrogen H"},
	{"hydrogen-medium", "Hydrogen M"},
	{"hydrogen-low", "Hydrogen L"},
	{"hydrogen", "Hydrogen"},
	{"neon-xhigh", "Neon XH"},
	{"neon-high", "Neon H"},
	{"neon-medium", "Neon M"},
	{"neon-low", "Neon L"},
	{"neon", "Neon"},
	{"carbon", "Carbon"},
	{"opus", "Opus"},
	{"sonnet", "Sonnet"},
}

func friendlyModel(raw string) string {
	if raw == "" {
		return "—"
	}
	m := strings.ToLower(raw)
	for _, entry := range modelLabels {
		if strings.Contains(m, entry.substr) {
			return entry.label
		}
	}
	return raw
}

func formatTokens(n int64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	}
	return fmt.Sprintf("%d", n)
}

func formatAge(now, then time.Time) string {
	if then.IsZero() {
		return "—"
	}
	d := max(0, now.Sub(then))
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
}

func csiLen(s string, i int) int {
	if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
		j := i + 2
		for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
			j++
		}
		if j < len(s) {
			return j + 1 - i
		}
	}
	return 0
}

// visibleWidth returns the number of visible terminal columns in s, skipping ANSI CSI sequences.
func visibleWidth(s string) int {
	n := 0
	for i := 0; i < len(s); {
		if cl := csiLen(s, i); cl > 0 {
			i += cl
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		n++
		i += size
	}
	return n
}

// ClipVisible truncates s to at most maxW visible columns while preserving ANSI CSI codes.
// If truncated or if a CSI sequence was opened, it appends ansiReset so colors never bleed.
func ClipVisible(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if visibleWidth(s) <= maxW {
		if strings.Contains(s, "\x1b[") && !strings.HasSuffix(s, ansiReset) {
			return s + ansiReset
		}
		return s
	}
	limit := maxW - 1
	var b strings.Builder
	vis := 0
	sawCSI := false
	for i := 0; i < len(s); {
		if cl := csiLen(s, i); cl > 0 {
			sawCSI = true
			b.WriteString(s[i : i+cl])
			i += cl
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		if vis >= limit {
			break
		}
		b.WriteString(s[i : i+size])
		vis++
		i += size
	}
	b.WriteRune('…')
	if sawCSI {
		b.WriteString(ansiReset)
	}
	return b.String()
}

// PadVisible clips s to width visible columns and pads trailing spaces to exact width.
func PadVisible(s string, width int) string {
	if width <= 0 {
		return ""
	}
	clipped := ClipVisible(s, width)
	vw := visibleWidth(clipped)
	if vw < width {
		return clipped + strings.Repeat(" ", width-vw)
	}
	return clipped
}

func quotaUnavailableLine(q *QuotaSnapshot, msgMax, clipW int) string {
	return ClipVisible(fmt.Sprintf("%sQuota: unavailable (%s)%s", ansiDim, truncate(q.Err, msgMax), ansiReset), clipW)
}

// RenderQuotaLinesCompact renders compact quota and burn-rate lines clipped to maxW visible columns.
func RenderQuotaLinesCompact(q *QuotaSnapshot, maxW int) []string {
	if q == nil {
		return nil
	}
	rowMax := min(maxW, 46)
	if q.Err != "" && len(q.Groups) == 0 {
		return []string{quotaUnavailableLine(q, max(10, rowMax-20), rowMax)}
	}
	var lines []string
	for _, g := range q.Groups {
		if !shouldRenderQuotaGroup(g) {
			continue
		}
		staleTag := ""
		if len(lines) == 0 && q.Stale {
			staleTag = ansiDim + " (stale)" + ansiReset
		}
		lines = append(lines, ClipVisible(fmt.Sprintf("%sQuota (%s)%s%s", ansiDim, quotaGroupLabel(g.Name), ansiReset, staleTag), rowMax))
		for _, bk := range orderedQuotaBuckets(g.Buckets) {
			winLabel, bar, pctStr, rateStr, projStr, rstStr := formatQuotaBucketParts(bk, 8, true)
			lines = append(lines, ClipVisible(fmt.Sprintf("%s%s:%s %s %s%s%s%s", ansiDim, winLabel, ansiReset, bar, pctStr, rateStr, projStr, rstStr), rowMax))
		}
	}
	return lines
}

func formatQuotaBucketParts(bk QuotaBucket, barW int, compact bool) (winLabel, bar, pctStr, rateStr, projStr, rstStr string) {
	winLabel = "Wk"
	if bk.Window == Window5h {
		winLabel = "5h"
	}
	bar = renderQuotaBar(int(bk.UsedPct+0.5), barW)
	pctVal := fmt.Sprintf("%.0f%%", bk.UsedPct)
	if compact {
		pctStr = fmt.Sprintf("%s%3.0f%%%s", quotaColor(bk.UsedPct), bk.UsedPct, ansiReset)
	} else {
		pctStr = fmt.Sprintf("%s%4s%s", quotaColor(bk.UsedPct), pctVal, ansiReset)
	}

	unit, rate := "h", bk.BurnRatePerHour
	if bk.Window == WindowWeekly {
		unit, rate = "d", rate*24
	}
	switch {
	case bk.BurnRatePerHour <= 0 && compact:
		rateStr = ansiDim + "  idle " + ansiReset
	case bk.BurnRatePerHour <= 0:
		rateStr = ansiDim + "   idle  " + ansiReset
	case compact && rate >= 100:
		rateStr = fmt.Sprintf(" %4.0f%%/%s", rate, unit)
	case compact:
		rateStr = fmt.Sprintf(" %4.1f%%/%s", rate, unit)
	default:
		rateStr = fmt.Sprintf(" %6.1f%%/%s", rate, unit)
	}

	if bk.WillExhaust {
		pColor := ansiYellow
		if (bk.Window == Window5h && bk.TimeToEmpty < 30*time.Minute) ||
			(bk.Window == WindowWeekly && bk.TimeToEmpty < 12*time.Hour) {
			pColor = ansiBold + ansiRed
		}
		empty := "empty ~" + formatDurationShort(bk.TimeToEmpty)
		if compact {
			projStr = " " + pColor + empty + ansiReset
		} else {
			projStr = fmt.Sprintf("%s%-12s%s", pColor, empty, ansiReset)
		}
	} else if bk.ResetTime.IsZero() {
		if compact {
			projStr = ansiDim + " unused" + ansiReset
		} else {
			projStr = ansiDim + fmt.Sprintf("%-8s", "unused") + ansiReset
		}
	} else if compact {
		projStr = ansiDim + fmt.Sprintf(" proj %2.0f%%", bk.ProjectedEndPct) + ansiReset
	} else {
		projStr = ansiDim + fmt.Sprintf("proj %2.0f%%", bk.ProjectedEndPct) + ansiReset
	}

	if !bk.ResetTime.IsZero() && bk.TimeUntilReset > 0 {
		gap := "  "
		if compact {
			gap = " "
		}
		rstStr = fmt.Sprintf("%s%srst %s%s", gap, ansiDim, formatDurationShort(bk.TimeUntilReset), ansiReset)
	}
	return winLabel, bar, pctStr, rateStr, projStr, rstStr
}

func renderQuotaBlock(b *strings.Builder, q *QuotaSnapshot, w int) {
	if q == nil {
		return
	}
	if q.Err != "" && len(q.Groups) == 0 {
		b.WriteString(quotaUnavailableLine(q, 58, w) + "\n")
		return
	}
	staleTag := ""
	if q.Stale {
		staleTag = ansiDim + " (stale)" + ansiReset
	}
	firstGroup := true
	for _, g := range q.Groups {
		if !shouldRenderQuotaGroup(g) {
			continue
		}
		prefix := fmt.Sprintf("Quota (%s)  ", quotaGroupLabel(g.Name))
		indent := strings.Repeat(" ", len(prefix))
		for i, bk := range orderedQuotaBuckets(g.Buckets) {
			lead := indent
			if i == 0 {
				lead = ansiDim + prefix + ansiReset
			}
			winLabel, bar, pctStr, rateStr, projStr, rstStr := formatQuotaBucketParts(bk, 10, false)
			lineStale := ""
			if firstGroup && i == 0 {
				lineStale = staleTag
			}
			line := fmt.Sprintf("%s%s%s:%s %s%s%s  %s%s%s", lead, ansiDim, winLabel, ansiReset, bar, pctStr, rateStr, projStr, rstStr, lineStale)
			b.WriteString(ClipVisible(line, w) + "\n")
		}
		firstGroup = false
	}
}

func shouldRenderQuotaGroup(g QuotaGroup) bool {
	if strings.Contains(strings.ToLower(g.Name), "gemini") {
		return true
	}
	for _, b := range g.Buckets {
		if b.RemainingFraction < 0.999 {
			return true
		}
	}
	return false
}

func quotaGroupLabel(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "gemini"):
		return "Gemini"
	case strings.Contains(lower, "claude"):
		return "Claude/GPT"
	default:
		return truncate(name, 10)
	}
}

func orderedQuotaBuckets(buckets []QuotaBucket) []QuotaBucket {
	out := make([]QuotaBucket, 0, len(buckets))
	for _, want5h := range []bool{true, false} {
		for _, b := range buckets {
			if (b.Window == Window5h) == want5h {
				out = append(out, b)
			}
		}
	}
	return out
}

func quotaColor(usedPct float64) string {
	if usedPct >= 85 {
		return ansiRed
	}
	if usedPct >= 60 {
		return ansiYellow
	}
	return ansiGreen
}

func renderQuotaBar(pct, width int) string {
	return renderColoredBar(pct, width, quotaColor(float64(pct)))
}

func formatDurationShort(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}
