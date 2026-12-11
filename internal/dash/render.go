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
	warn = opts.ContextWarnTokens
	if warn <= 0 {
		warn = highContextWarnTokens
	}
	crit = opts.ContextCritTokens
	if crit <= 0 {
		crit = highContextCritTokens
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

func renderHeaderLine(s Snapshot, opts RenderOptions, maxW int) string {
	title := opts.Session
	if title == "" {
		title = "BorderSquirrel"
	}
	if opts.YOLO && maxW < 45 {
		title = truncate(title, maxInt(4, maxW-18))
	}
	blinktBadge := ansiGrey + "blinkt:off" + ansiReset
	if opts.BlinktActive {
		blinktBadge = ansiGreen + "● blinkt" + ansiReset
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s%sAGENTS%s  %s%s%s", ansiBold, ansiCyan, ansiReset, ansiBold, title, ansiReset)
	if opts.YOLO {
		fmt.Fprintf(&b, "  %s%s[YOLO]%s", ansiBold, ansiRed, ansiReset)
	}
	if stalled := countStalledAgents(s); stalled > 0 {
		fmt.Fprintf(&b, "  %s%s[STALLED:%d]%s", ansiBold, ansiRed, stalled, ansiReset)
	}
	if s.SwarmTitle != "" {
		fmt.Fprintf(&b, "  %s[%s]%s", ansiMagenta, truncate(s.SwarmTitle, 24), ansiReset)
	}
	fmt.Fprintf(&b, "  •  %s  •  %s", blinktBadge, s.GeneratedAt.Format("15:04:05"))
	wtCount := opts.WorktreeCount
	if wtCount == 0 {
		wtCount = s.WorktreeCount
	}
	brCount := opts.LocalBranchCount
	if brCount == 0 {
		brCount = s.LocalBranchCount
	}
	if wtCount > 0 || brCount > 0 {
		fmt.Fprintf(&b, "  •  %swt:%d br:%d%s", ansiDim, wtCount, brCount, ansiReset)
	}
	return clipVisible(b.String(), maxW)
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
	displayName := truncate(agentDisplayName(a, hasCTO), width)
	return padVisible(roles.FormatNameANSI(b, displayName), width)
}

func renderAgentRoleCell(b roles.Badge, width int) string {
	return padVisible(roles.FormatBadgeANSI(b), width)
}

func countStalledAgents(s Snapshot) int {
	count := 0
	for _, a := range s.Agents {
		if a.State == StateStalled {
			count++
		}
	}
	if s.StalledWorkers > count {
		return s.StalledWorkers
	}
	return count
}

func formatWorkersCount(active, waiting, stalled, total int) string {
	waitStr := ""
	if waiting > 0 {
		waitStr = fmt.Sprintf(" · %s%d waiting%s", ansiYellow, waiting, ansiReset)
	}
	stallStr := ""
	if stalled > 0 {
		stallStr = fmt.Sprintf(" · %s%d stalled%s", ansiRed+ansiBold, stalled, ansiReset)
	}
	return fmt.Sprintf("%s%d working%s%s%s / %d total", ansiCyan+ansiBold, active, ansiReset, waitStr, stallStr, total)
}

func selectVisibleAgents(agents []AgentSummary, maxKilled int) (visible []AgentSummary, hiddenKilled int) {
	if maxKilled < 0 {
		maxKilled = 0
	}
	type indexedAgent struct {
		idx   int
		agent AgentSummary
	}
	var live []AgentSummary
	var killed []indexedAgent
	for i, a := range agents {
		if a.State == StateKilled {
			killed = append(killed, indexedAgent{idx: i, agent: a})
		} else {
			live = append(live, a)
		}
	}

	visible = make([]AgentSummary, 0, len(live)+minInt(len(killed), maxKilled))
	visible = append(visible, live...)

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

	// Pick the most recent killed workers by LastActivity descending, breaking ties by original order.
	sort.Slice(killed, func(i, j int) bool {
		ti, tj := killed[i].agent.LastActivity, killed[j].agent.LastActivity
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return killed[i].idx < killed[j].idx
	})
	kept := killed[:maxKilled]
	// Preserve relative slice order among the retained killed workers.
	sort.Slice(kept, func(i, j int) bool {
		return kept[i].idx < kept[j].idx
	})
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
	return padVisible(text, width)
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
		if !a.BgCmdSince.IsZero() && !now.IsZero() {
			action = fmt.Sprintf("[%s] %s", formatAge(now, a.BgCmdSince), desc)
		} else {
			action = desc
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
	pct := int((a.LastContextTokens * 100) / crit)
	if pct < 0 {
		pct = 0
	}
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
	if len(a.ActivityBuckets) == 0 {
		return fmt.Sprintf("%s%*s%s", ansiDim, width, "—", ansiReset)
	}
	buckets := a.ActivityBuckets
	if len(buckets) > width {
		buckets = buckets[len(buckets)-width:]
	}
	spark := renderSparkline(buckets)
	if spark == "" {
		return fmt.Sprintf("%s%*s%s", ansiDim, width, "—", ansiReset)
	}
	return padVisible(ansiCyan+spark+ansiReset, width)
}

func renderHeaderColumn(s Snapshot, opts RenderOptions, maxW int) []string {
	title := opts.Session
	if title == "" {
		title = "BorderSquirrel"
	}
	blinktBadge := ansiGrey + "blinkt:off" + ansiReset
	if opts.BlinktActive {
		blinktBadge = ansiGreen + "● blinkt" + ansiReset
	}

	var badges string
	badgeVis := 0
	if opts.YOLO {
		badges += fmt.Sprintf(" %s%s[YOLO]%s", ansiBold, ansiRed, ansiReset)
		badgeVis += 7
	}
	if stalled := countStalledAgents(s); stalled > 0 {
		tag := fmt.Sprintf("[STALLED:%d]", stalled)
		badges += fmt.Sprintf(" %s%s%s%s", ansiBold, ansiRed, tag, ansiReset)
		badgeVis += 1 + len(tag)
	}
	if maxTitle := maxW - 8 - badgeVis; maxTitle > 0 && utf8.RuneCountInString(title) > maxTitle {
		title = truncate(title, maxInt(4, maxTitle))
	}

	line1 := fmt.Sprintf("%s%sAGENTS%s  %s%s%s%s", ansiBold, ansiCyan, ansiReset, ansiBold, title, ansiReset, badges)
	meta := fmt.Sprintf("%s  •  %s", blinktBadge, s.GeneratedAt.Format("15:04:05"))

	lines := []string{
		clipVisible(line1, maxW),
		clipVisible(meta, maxW),
	}
	wtCount := opts.WorktreeCount
	if wtCount == 0 {
		wtCount = s.WorktreeCount
	}
	brCount := opts.LocalBranchCount
	if brCount == 0 {
		brCount = s.LocalBranchCount
	}
	if wtCount > 0 || brCount > 0 {
		lines = append(lines, clipVisible(fmt.Sprintf("%swt:%d br:%d%s", ansiDim, wtCount, brCount, ansiReset), maxW))
	}
	if s.SwarmTitle != "" {
		lines = append(lines, clipVisible(fmt.Sprintf("%s[%s]%s", ansiMagenta, truncate(s.SwarmTitle, maxInt(8, maxW-2)), ansiReset), maxW))
	}
	if s.SwarmGoal != "" {
		lines = append(lines, clipVisible(fmt.Sprintf("%sGoal: %s%s", ansiDim, truncate(s.SwarmGoal, maxInt(8, maxW-6)), ansiReset), maxW))
	}
	return lines
}

func renderAgentSummaryLines(s Snapshot, maxW int) []string {
	totalTok, cachePct, extStr := computeStats(s)
	workersLine := fmt.Sprintf("%sWorkers:%s %s%s",
		ansiDim, ansiReset, formatWorkersCount(s.ActiveWorkers, s.WaitingWorkers, countStalledAgents(s), s.TotalWorkers), extStr)
	toolsLine := fmt.Sprintf("%sTools:%s %d   %sTokens:%s %s",
		ansiDim, ansiReset, s.TotalToolCalls, ansiDim, ansiReset, formatTokens(totalTok))
	cacheLine := fmt.Sprintf("%sCache:%s          %s %d%%",
		ansiDim, ansiReset, renderBar(cachePct, 14), cachePct)
	buckets := s.ActivityBuckets
	if maxSpark := maxW - 16; maxSpark > 0 && len(buckets) > maxSpark {
		buckets = buckets[len(buckets)-maxSpark:]
	}
	spark := renderSparkline(buckets)
	actLine := fmt.Sprintf("%sActivity (10m):%s %s%s%s",
		ansiDim, ansiReset, ansiCyan, spark, ansiReset)

	lines := []string{
		clipVisible(workersLine, maxW),
		clipVisible(toolsLine, maxW),
		clipVisible(cacheLine, maxW),
		clipVisible(actLine, maxW),
	}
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

func renderCacheRegressionLine(a *CacheRegressionAlert, maxW int) string {
	agent := a.Agent
	if agent == "" {
		agent = "agent"
	}
	line := fmt.Sprintf("%s%sCache Alert:%s    %s%s: %s%s",
		ansiRed, ansiBold, ansiReset, ansiYellow, agent, a.Reason, ansiReset)
	return clipVisible(line, maxW)
}

func renderAgentRoster(s Snapshot, opts RenderOptions, w int) []string {
	if len(s.Agents) == 0 {
		return []string{clipVisible(ansiDim+"  Waiting for Chief of Staff / local /swarm activity..."+ansiReset, w)}
	}
	hasCTO := hasCTOAgent(s.Agents)
	visibleAgents, hiddenKilled := selectVisibleAgents(s.Agents, maxKilledAgentRows)
	var lines []string

	switch {
	case w >= 116:
		actionW := maxInt(12, w-89)
		lines = append(lines, clipVisible(fmt.Sprintf("%s%-16s %-12s %-10s %-11s %5s %6s %4s %-10s %-*s %4s%s",
			ansiDim, "AGENT", "ROLE", "STATE", "MODEL", "TOOLS", "TOKENS", "CTX%", "ACT", actionW, "ACTION", "AGE", ansiReset), w))
		for _, a := range visibleAgents {
			b := classifyAgentBadge(a, opts.Session)
			line := fmt.Sprintf("%s %s %s %-11s %5d %s %s %s %s %4s",
				renderAgentNameCell(a, b, hasCTO, 16),
				renderAgentRoleCell(b, 12),
				renderStateBadge(a.State),
				truncate(friendlyModel(a.Model), 11),
				a.ToolCalls,
				renderAgentTokensWithOpts(a, 6, opts),
				renderAgentCtxCell(a, opts, 4),
				renderAgentSparkCell(a, 10),
				renderAgentActionAt(a, actionW, s.GeneratedAt),
				formatAge(s.GeneratedAt, a.LastActivity),
			)
			lines = append(lines, clipVisible(line, w))
		}
	case w >= 100:
		actionW := maxInt(12, w-71)
		lines = append(lines, clipVisible(fmt.Sprintf("%s%-15s %-12s %-10s %-11s %6s %4s %-*s %4s%s",
			ansiDim, "AGENT", "ROLE", "STATE", "MODEL", "TOKENS", "CTX%", actionW, "ACTION", "AGE", ansiReset), w))
		for _, a := range visibleAgents {
			b := classifyAgentBadge(a, opts.Session)
			line := fmt.Sprintf("%s %s %s %-11s %s %s %s %4s",
				renderAgentNameCell(a, b, hasCTO, 15),
				renderAgentRoleCell(b, 12),
				renderStateBadge(a.State),
				truncate(friendlyModel(a.Model), 11),
				renderAgentTokensWithOpts(a, 6, opts),
				renderAgentCtxCell(a, opts, 4),
				renderAgentActionAt(a, actionW, s.GeneratedAt),
				formatAge(s.GeneratedAt, a.LastActivity),
			)
			lines = append(lines, clipVisible(line, w))
		}
	case w >= 84:
		actionW := maxInt(12, w-73)
		lines = append(lines, clipVisible(fmt.Sprintf("%s%-15s %-12s %-10s %-11s %5s %7s %-*s %5s%s",
			ansiDim, "AGENT", "ROLE", "STATE", "MODEL", "TOOLS", "TOKENS", actionW, "ACTION", "AGE", ansiReset), w))
		for _, a := range visibleAgents {
			b := classifyAgentBadge(a, opts.Session)
			line := fmt.Sprintf("%s %s %s %-11s %5d %s %s %5s",
				renderAgentNameCell(a, b, hasCTO, 15),
				renderAgentRoleCell(b, 12),
				renderStateBadge(a.State),
				truncate(friendlyModel(a.Model), 11),
				a.ToolCalls,
				renderAgentTokensWithOpts(a, 7, opts),
				renderAgentActionAt(a, actionW, s.GeneratedAt),
				formatAge(s.GeneratedAt, a.LastActivity),
			)
			lines = append(lines, clipVisible(line, w))
		}
	default:
		actionW := maxInt(16, w-46)
		lines = append(lines, clipVisible(fmt.Sprintf("%s%-12s %-8s %-10s %6s %-*s %4s%s",
			ansiDim, "AGENT", "ROLE", "STATE", "TOKENS", actionW, "ACTION", "AGE", ansiReset), w))
		for _, a := range visibleAgents {
			b := classifyAgentBadge(a, opts.Session)
			line := fmt.Sprintf("%s %s %s %s %s %4s",
				renderAgentNameCell(a, b, hasCTO, 12),
				renderAgentRoleCell(b, 8),
				renderStateBadge(a.State),
				renderAgentTokensWithOpts(a, 6, opts),
				renderAgentActionAt(a, actionW, s.GeneratedAt),
				formatAge(s.GeneratedAt, a.LastActivity),
			)
			lines = append(lines, clipVisible(line, w))
		}
	}

	if hiddenKilled > 0 {
		lines = append(lines, clipVisible(fmt.Sprintf("  %s+%d more killed%s", ansiDim, hiddenKilled, ansiReset), w))
	}
	return lines
}

func renderThreeColumns(col1, col2, col3 []string, w1, w2, w3 int) string {
	rows := maxInt(len(col1), maxInt(len(col2), len(col3)))
	var b strings.Builder
	for i := 0; i < rows; i++ {
		var c1, c2, c3 string
		if i < len(col1) {
			c1 = col1[i]
		}
		if i < len(col2) {
			c2 = col2[i]
		}
		if i < len(col3) {
			c3 = col3[i]
		}
		b.WriteString(padVisible(c1, w1) + ansiGrey + " │ " + ansiReset + padVisible(c2, w2) + ansiGrey + " │ " + ansiReset + clipVisible(c3, w3) + "\n")
	}
	return b.String()
}

func renderTwoColumns(left, right []string, leftW, rightW int) string {
	rows := maxInt(len(left), len(right))
	var b strings.Builder
	for i := 0; i < rows; i++ {
		var l, r string
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		if r == "" {
			b.WriteString(padVisible(l, leftW) + ansiGrey + " │" + ansiReset + "\n")
		} else {
			b.WriteString(padVisible(l, leftW) + ansiGrey + " │ " + ansiReset + clipVisible(r, rightW) + "\n")
		}
	}
	return b.String()
}

func renderWide(s Snapshot, opts RenderOptions, w int) string {
	var b strings.Builder

	// Top 3-column strip: Header | Agent Summary | Quota
	var topRows int
	if s.Quota != nil {
		avail := w - 6
		col1W := minInt(34, maxInt(24, avail*28/100))
		col3W := minInt(44, maxInt(28, avail*36/100))
		col2W := avail - col1W - col3W

		headerCol := renderHeaderColumn(s, opts, col1W)
		summaryCol := renderAgentSummaryLines(s, col2W)
		quotaCol := renderQuotaLinesCompact(s.Quota, col3W)
		topRows = maxInt(len(headerCol), maxInt(len(summaryCol), len(quotaCol)))
		b.WriteString(renderThreeColumns(headerCol, summaryCol, quotaCol, col1W, col2W, col3W))
	} else {
		col1W := minInt(42, maxInt(28, (w-3)*38/100))
		col2W := w - 3 - col1W
		headerCol := renderHeaderColumn(s, opts, col1W)
		summaryCol := renderAgentSummaryLines(s, col2W)
		topRows = maxInt(len(headerCol), len(summaryCol))
		b.WriteString(renderTwoColumns(headerCol, summaryCol, col1W, col2W))
	}
	b.WriteString(ansiGrey + strings.Repeat("─", w) + ansiReset + "\n")

	// Middle full-width hero band: Agent Roster
	rosterLines := renderAgentRoster(s, opts, w)
	for _, line := range rosterLines {
		b.WriteString(line + "\n")
	}

	// Bottom 2-column strip: Recent Events | Swarm / Fleet Board
	esc := activeEscalation(s)
	hasEvents := len(s.RecentEvents) > 0
	hasBoard := esc != nil || len(s.BoardPosts) > 0
	if !hasEvents && !hasBoard {
		return b.String()
	}

	b.WriteString(ansiGrey + strings.Repeat("─", w) + ansiReset + "\n")
	leftBotW := (w - 3) / 2
	rightBotW := w - 3 - leftBotW

	var eventsCol []string
	if hasEvents {
		maxEvents := 6
		if opts.Height > 0 {
			used := topRows + 1 + len(rosterLines) + 2
			availH := opts.Height - used
			if availH < 2 {
				availH = 2
			}
			if availH < maxEvents {
				maxEvents = availH
			}
		}
		events := s.RecentEvents
		if len(events) > maxEvents {
			events = events[:maxEvents]
		}
		eventsCol = append(eventsCol, clipVisible(ansiDim+"RECENT EVENTS"+ansiReset, leftBotW))
		for _, ev := range events {
			summaryMax := maxInt(10, leftBotW-25)
			line := fmt.Sprintf("  %s%s%s  %s%-12s%s  %s",
				ansiGrey, ev.Time.Local().Format("15:04:05"), ansiReset,
				ansiCyan, truncate(ev.Agent, 12), ansiReset,
				truncate(ev.Summary, summaryMax),
			)
			eventsCol = append(eventsCol, clipVisible(line, leftBotW))
		}
	} else {
		eventsCol = append(eventsCol, clipVisible(ansiDim+"RECENT EVENTS"+ansiReset, leftBotW))
		eventsCol = append(eventsCol, clipVisible(ansiDim+"  (none)"+ansiReset, leftBotW))
	}

	var boardCol []string
	if esc != nil {
		boardCol = append(boardCol, renderEscalationBanner(esc, rightBotW))
	}
	if len(s.BoardPosts) > 0 {
		boardCol = append(boardCol, clipVisible(fmt.Sprintf("%sSWARM BOARD (#%d)%s", ansiDim, s.BoardHead, ansiReset), rightBotW))
		posts := s.BoardPosts
		if len(posts) > 5 {
			posts = posts[:5]
		}
		for _, p := range posts {
			seqStr := fmt.Sprintf("%d", p.Seq)
			hhmm := "--:--"
			if !p.Time.IsZero() {
				hhmm = p.Time.Format("15:04")
			}
			prefixLen := 2 + 1 + len(seqStr) + 1 + 5 + 1 + 10 + 1
			summaryMax := maxInt(8, rightBotW-prefixLen)
			line := fmt.Sprintf("  %s#%s%s %s%s%s %s%-10s%s %s",
				ansiMagenta, seqStr, ansiReset,
				ansiGrey, hhmm, ansiReset,
				ansiCyan, truncate(p.Agent, 10), ansiReset,
				truncate(p.Summary, summaryMax),
			)
			boardCol = append(boardCol, clipVisible(line, rightBotW))
		}
	} else if esc == nil {
		boardCol = append(boardCol, clipVisible(ansiDim+"SWARM BOARD"+ansiReset, rightBotW))
		boardCol = append(boardCol, clipVisible(ansiDim+"  (no posts)"+ansiReset, rightBotW))
	}

	b.WriteString(renderTwoColumns(eventsCol, boardCol, leftBotW, rightBotW))
	return b.String()
}

func formatMediumKPILine(active, waiting, stalled, total, tools int, totalTok int64, cachePct int, extStr string, maxW int) string {
	workersFull := formatWorkersCount(active, waiting, stalled, total)
	workersCompact := fmt.Sprintf("%s%d working%s/%d", ansiCyan+ansiBold, active, ansiReset, total)
	if waiting > 0 {
		workersCompact = fmt.Sprintf("%s%dw%s·%s%dwait%s/%d", ansiCyan+ansiBold, active, ansiReset, ansiYellow, waiting, ansiReset, total)
	}
	if stalled > 0 {
		workersCompact = fmt.Sprintf("%s·%s%dstall%s", workersCompact, ansiRed+ansiBold, stalled, ansiReset)
	}
	for _, workers := range []string{workersFull, workersCompact} {
		for _, gap := range []string{"   ", "  ", " "} {
			ext := extStr
			if gap != "   " && ext != "" {
				ext = " " + strings.TrimLeft(ext, " ")
			}
			line := fmt.Sprintf(
				"%sWorkers:%s %s%s%sTools:%s %d%s%sTokens:%s %s%s",
				ansiDim, ansiReset, workers,
				gap, ansiDim, ansiReset, tools,
				gap, ansiDim, ansiReset, formatTokens(totalTok), ext,
			)
			if visibleWidth(line) <= maxW {
				return line
			}
		}
	}
	return fmt.Sprintf(
		"%sWorkers:%s %s %sTools:%s %d %sTokens:%s %s %s",
		ansiDim, ansiReset, workersCompact,
		ansiDim, ansiReset, tools,
		ansiDim, ansiReset, formatTokens(totalTok), strings.TrimLeft(extStr, " "),
	)
}

func renderMedium(s Snapshot, opts RenderOptions, w int) string {
	var b strings.Builder
	divW := minInt(w, 96)

	b.WriteString(renderHeaderLine(s, opts, w) + "\n")
	if s.SwarmGoal != "" {
		goal := fmt.Sprintf("%sGoal: %s%s", ansiDim, truncate(s.SwarmGoal, divW-6), ansiReset)
		b.WriteString(clipVisible(goal, w) + "\n")
	}
	b.WriteString(ansiGrey + strings.Repeat("─", divW) + ansiReset + "\n")

	// KPI summary row
	totalTok, cachePct, extStr := computeStats(s)
	kpiLine := formatMediumKPILine(s.ActiveWorkers, s.WaitingWorkers, countStalledAgents(s), s.TotalWorkers, s.TotalToolCalls, totalTok, cachePct, extStr, w)
	b.WriteString(clipVisible(kpiLine, w) + "\n")

	// Activity sparkline + cache bar
	spark := renderSparkline(s.ActivityBuckets)
	cacheBar := renderBar(cachePct, 14)
	actLine := fmt.Sprintf("%sActivity (10m):%s %s%s%s   %sCache:%s %s %d%%",
		ansiDim, ansiReset, ansiCyan, spark, ansiReset,
		ansiDim, ansiReset, cacheBar, cachePct,
	)
	b.WriteString(clipVisible(actLine, w) + "\n")
	if s.CacheRegressionAlert != nil {
		b.WriteString(renderCacheRegressionLine(s.CacheRegressionAlert, w) + "\n")
	}
	if s.CriticStats != nil && s.CriticStats.Total > 0 {
		b.WriteString(renderCriticIndicator(s.CriticStats, w) + "\n")
	}
	if s.MergeQueue != nil && s.MergeQueue.Total > 0 {
		for _, mqLine := range renderMergeQueueStrip(s.MergeQueue, w) {
			b.WriteString(mqLine + "\n")
		}
	}
	if s.Quota != nil {
		renderQuotaBlock(&b, s.Quota, w)
	}
	b.WriteString(ansiGrey + strings.Repeat("─", divW) + ansiReset + "\n")

	// Agents table (shared full-width hero band)
	for _, line := range renderAgentRoster(s, opts, w) {
		b.WriteString(line + "\n")
	}

	// Swarm board feed
	esc := activeEscalation(s)
	if esc != nil || len(s.BoardPosts) > 0 {
		b.WriteString(ansiGrey + strings.Repeat("─", divW) + ansiReset + "\n")
		if esc != nil {
			b.WriteString(renderEscalationBanner(esc, w) + "\n")
		}
	}
	if len(s.BoardPosts) > 0 {
		fmt.Fprintf(&b, "%sSWARM BOARD (#%d)%s\n", ansiDim, s.BoardHead, ansiReset)
		for _, p := range s.BoardPosts {
			seqStr := fmt.Sprintf("%d", p.Seq)
			hhmm := "--:--"
			if !p.Time.IsZero() {
				hhmm = p.Time.Format("15:04")
			}
			prefixLen := 3 + len(seqStr) + 2 + 5 + 2 + 14 + 2
			summaryMax := maxInt(10, divW-prefixLen)
			line := fmt.Sprintf("  %s#%s%s  %s%s%s  %s%-14s%s  %s",
				ansiMagenta, seqStr, ansiReset,
				ansiGrey, hhmm, ansiReset,
				ansiCyan, truncate(p.Agent, 14), ansiReset,
				truncate(p.Summary, summaryMax),
			)
			b.WriteString(clipVisible(line, w) + "\n")
		}
	}

	// Recent events feed
	if len(s.RecentEvents) > 0 {
		events := s.RecentEvents
		if len(s.BoardPosts) > 0 && len(events) > 4 {
			events = events[:4]
		}
		b.WriteString(ansiGrey + strings.Repeat("─", divW) + ansiReset + "\n")
		b.WriteString(ansiDim + "RECENT EVENTS" + ansiReset + "\n")
		for _, ev := range events {
			line := fmt.Sprintf("  %s%s%s  %s%-14s%s  %s",
				ansiGrey, ev.Time.Local().Format("15:04:05"), ansiReset,
				ansiCyan, truncate(ev.Agent, 14), ansiReset,
				truncate(ev.Summary, maxInt(20, w-28)),
			)
			b.WriteString(clipVisible(line, w) + "\n")
		}
	}

	return b.String()
}

func renderNarrow(s Snapshot, opts RenderOptions, w int) string {
	var b strings.Builder

	b.WriteString(renderHeaderLine(s, opts, w) + "\n")
	if s.SwarmGoal != "" {
		goal := fmt.Sprintf("%sGoal: %s%s", ansiDim, truncate(s.SwarmGoal, maxInt(10, w-6)), ansiReset)
		b.WriteString(clipVisible(goal, w) + "\n")
	}
	b.WriteString(ansiGrey + strings.Repeat("─", w) + ansiReset + "\n")

	totalTok, cachePct, extStr := computeStats(s)
	stalledPart := ""
	if stalled := countStalledAgents(s); stalled > 0 {
		stalledPart = fmt.Sprintf(" · %s%d stalled%s", ansiRed+ansiBold, stalled, ansiReset)
	}
	workersLine := fmt.Sprintf("%sWorkers:%s %s%d active%s%s / %d total%s",
		ansiDim, ansiReset, ansiCyan+ansiBold, s.ActiveWorkers, ansiReset, stalledPart, s.TotalWorkers, extStr)
	toolsLine := fmt.Sprintf("%sTools:%s %d   %sTokens:%s %s",
		ansiDim, ansiReset, s.TotalToolCalls, ansiDim, ansiReset, formatTokens(totalTok))
	spark := renderSparkline(s.ActivityBuckets)
	actLine := fmt.Sprintf("%sActivity:%s %s%s%s", ansiDim, ansiReset, ansiCyan, spark, ansiReset)
	cacheLine := fmt.Sprintf("%sCache:%s %s %d%%", ansiDim, ansiReset, renderBar(cachePct, 10), cachePct)

	b.WriteString(clipVisible(workersLine, w) + "\n")
	b.WriteString(clipVisible(toolsLine, w) + "\n")
	b.WriteString(clipVisible(cacheLine, w) + "\n")
	if s.CacheRegressionAlert != nil {
		b.WriteString(renderCacheRegressionLine(s.CacheRegressionAlert, w) + "\n")
	}
	b.WriteString(clipVisible(actLine, w) + "\n")
	if s.CacheRegressionAlert != nil {
		b.WriteString(renderCacheRegressionLine(s.CacheRegressionAlert, w) + "\n")
	}

	if s.Quota != nil {
		for _, line := range renderQuotaLinesCompact(s.Quota, w) {
			b.WriteString(line + "\n")
		}
	}

	if esc := activeEscalation(s); esc != nil {
		b.WriteString(renderEscalationBanner(esc, w) + "\n")
	}

	if len(s.Agents) > 0 || len(s.RecentEvents) > 0 {
		hint := ansiDim + "(narrow: widen >=76 for agents & events)" + ansiReset
		b.WriteString(clipVisible(hint, w) + "\n")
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
		agent := strings.TrimSpace(esc.Agent)
		if agent != "" {
			line += ansiDim + fmt.Sprintf(" (#%d %s)", esc.Seq, agent) + ansiReset
		} else {
			line += ansiDim + fmt.Sprintf(" (#%d)", esc.Seq) + ansiReset
		}
	}
	return clipVisible(line, maxW)
}

func renderStateBadge(s AgentState) string {
	switch s {
	case StateWorking:
		return ansiBlue + ansiBold + "● WORKING " + ansiReset
	case StateBgCmd:
		return ansiCyan + ansiBold + "◔ BG-CMD  " + ansiReset
	case StateWaiting:
		return ansiYellow + ansiBold + "◐ WAITING " + ansiReset
	case StateSuspect:
		return ansiYellow + ansiBold + "? SUSPECT " + ansiReset
	case StateStalled:
		return ansiRed + ansiBold + "! STALLED " + ansiReset
	case StateBackoff:
		return ansiMagenta + ansiBold + "◷ BACKOFF " + ansiReset
	case StateBlocked:
		return ansiRed + ansiBold + "✕ BLOCKED " + ansiReset
	case StateKilled:
		return ansiGrey + "✕ KILLED  " + ansiReset
	case StateError:
		return ansiRed + ansiBold + "✕ ERROR   " + ansiReset
	default:
		return ansiGreen + "✓ IDLE    " + ansiReset
	}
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
	line := fmt.Sprintf("%sCritic:%s %s%d pass%s / %s%d fail%s%s",
		ansiDim, ansiReset,
		ansiGreen, cs.Passed, ansiReset,
		ansiRed, cs.Failed, ansiReset,
		latest,
	)
	return clipVisible(line, maxW)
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
		ansiDim, ansiReset, pausedTag,
		ansiCyan, mq.Queued, ansiReset,
		ansiYellow, mq.Verifying, ansiReset,
		ansiGreen, mq.Merged, ansiReset,
		ansiRed, mq.Ejected, ansiReset,
	)
	var parts []string
	for i, it := range mq.Items {
		if i >= 4 {
			parts = append(parts, fmt.Sprintf("+%d more", len(mq.Items)-4))
			break
		}
		parts = append(parts, fmt.Sprintf("#%d(%s)", it.PRNumber, strings.ToLower(it.State)))
	}
	line2 := "  " + ansiDim + strings.Join(parts, " ") + ansiReset
	return []string{clipVisible(line1, maxW), clipVisible(line2, maxW)}
}

func renderSparkline(buckets []int) string {
	if len(buckets) == 0 {
		return ""
	}
	maxV := 0
	for _, v := range buckets {
		if v > maxV {
			maxV = v
		}
	}
	var out strings.Builder
	for _, v := range buckets {
		if v <= 0 || maxV == 0 {
			out.WriteRune('·')
			continue
		}
		idx := (v * (len(sparkBlocks) - 1)) / maxV
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sparkBlocks) {
			idx = len(sparkBlocks) - 1
		}
		out.WriteRune(sparkBlocks[idx])
	}
	return out.String()
}

func renderBar(pct, width int) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := (pct * width) / 100
	return ansiGreen + strings.Repeat("█", filled) + ansiGrey + strings.Repeat("░", width-filled) + ansiReset
}

func friendlyModel(raw string) string {
	if raw == "" {
		return "—"
	}
	m := strings.ToLower(raw)
	switch {
	case strings.Contains(m, "orchestrator-neon"):
		return "Orch (Neon)"
	case strings.Contains(m, "orchestrator"):
		return "Orchestrator"
	case strings.Contains(m, "hydrogen-xhigh"):
		return "Hydrogen XH"
	case strings.Contains(m, "hydrogen-high"):
		return "Hydrogen H"
	case strings.Contains(m, "hydrogen-medium"):
		return "Hydrogen M"
	case strings.Contains(m, "hydrogen-low"):
		return "Hydrogen L"
	case strings.Contains(m, "hydrogen"):
		return "Hydrogen"
	case strings.Contains(m, "neon-xhigh"):
		return "Neon XH"
	case strings.Contains(m, "neon-high"):
		return "Neon H"
	case strings.Contains(m, "neon-medium"):
		return "Neon M"
	case strings.Contains(m, "neon-low"):
		return "Neon L"
	case strings.Contains(m, "neon"):
		return "Neon"
	case strings.Contains(m, "carbon"):
		return "Carbon"
	case strings.Contains(m, "opus"):
		return "Opus"
	case strings.Contains(m, "sonnet"):
		return "Sonnet"
	default:
		return raw
	}
}

func formatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatAge(now, then time.Time) string {
	if then.IsZero() {
		return "—"
	}
	d := now.Sub(then)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// visibleWidth returns the number of visible terminal columns in s, skipping ANSI CSI sequences.
func visibleWidth(s string) int {
	n := 0
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			if j < len(s) {
				i = j + 1
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		n++
		i += size
	}
	return n
}

// ClipVisible truncates s to at most maxW visible columns while preserving ANSI CSI codes.
func ClipVisible(s string, maxW int) string {
	return clipVisible(s, maxW)
}

// clipVisible truncates s to at most maxW visible columns while preserving ANSI CSI codes.
// If truncated or if a CSI sequence was opened, it appends ansiReset so colors never bleed.
func clipVisible(s string, maxW int) string {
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
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			if j < len(s) {
				sawCSI = true
				b.WriteString(s[i : j+1])
				i = j + 1
				continue
			}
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
	return padVisible(s, width)
}

// padVisible clips s to width visible columns and pads trailing spaces to exact width.
func padVisible(s string, width int) string {
	if width <= 0 {
		return ""
	}
	clipped := clipVisible(s, width)
	vw := visibleWidth(clipped)
	if vw < width {
		return clipped + strings.Repeat(" ", width-vw)
	}
	return clipped
}

// RenderQuotaLinesCompact renders compact quota and burn-rate lines clipped to maxW visible columns.
func RenderQuotaLinesCompact(q *QuotaSnapshot, maxW int) []string {
	return renderQuotaLinesCompact(q, maxW)
}

func renderQuotaLinesCompact(q *QuotaSnapshot, maxW int) []string {
	if q == nil {
		return nil
	}
	rowMax := minInt(maxW, 46)
	if q.Err != "" && len(q.Groups) == 0 {
		msg := truncate(q.Err, maxInt(10, rowMax-20))
		return []string{clipVisible(fmt.Sprintf("%sQuota: unavailable (%s)%s", ansiDim, msg, ansiReset), rowMax)}
	}

	var lines []string
	firstGroup := true
	for _, g := range q.Groups {
		if !shouldRenderQuotaGroup(g) {
			continue
		}
		staleTag := ""
		if firstGroup && q.Stale {
			staleTag = ansiDim + " (stale)" + ansiReset
		}
		header := fmt.Sprintf("%sQuota (%s)%s%s", ansiDim, quotaGroupLabel(g.Name), ansiReset, staleTag)
		lines = append(lines, clipVisible(header, rowMax))

		for _, bk := range orderedQuotaBuckets(g.Buckets) {
			winLabel := "Wk"
			if bk.Window == Window5h {
				winLabel = "5h"
			}
			usedInt := int(bk.UsedPct + 0.5)
			bar := renderQuotaBar(usedInt, 8)
			pctStr := fmt.Sprintf("%s%3.0f%%%s", quotaColor(bk.UsedPct), bk.UsedPct, ansiReset)

			var rateStr string
			if bk.BurnRatePerHour <= 0 {
				rateStr = ansiDim + "  idle " + ansiReset
			} else if bk.Window == WindowWeekly {
				rate := bk.BurnRatePerHour * 24
				if rate >= 100 {
					rateStr = fmt.Sprintf(" %4.0f%%/d", rate)
				} else {
					rateStr = fmt.Sprintf(" %4.1f%%/d", rate)
				}
			} else {
				if bk.BurnRatePerHour >= 100 {
					rateStr = fmt.Sprintf(" %4.0f%%/h", bk.BurnRatePerHour)
				} else {
					rateStr = fmt.Sprintf(" %4.1f%%/h", bk.BurnRatePerHour)
				}
			}

			var projStr string
			if bk.WillExhaust {
				pColor := ansiYellow
				if (bk.Window == Window5h && bk.TimeToEmpty < 30*time.Minute) ||
					(bk.Window == WindowWeekly && bk.TimeToEmpty < 12*time.Hour) {
					pColor = ansiBold + ansiRed
				}
				projStr = fmt.Sprintf(" %s%s%s", pColor, "empty ~"+formatDurationShort(bk.TimeToEmpty), ansiReset)
			} else if bk.ResetTime.IsZero() {
				projStr = ansiDim + " unused" + ansiReset
			} else {
				projStr = ansiDim + fmt.Sprintf(" proj %2.0f%%", bk.ProjectedEndPct) + ansiReset
			}

			rstStr := ""
			if !bk.ResetTime.IsZero() && bk.TimeUntilReset > 0 {
				rstStr = fmt.Sprintf(" %srst %s%s", ansiDim, formatDurationShort(bk.TimeUntilReset), ansiReset)
			}

			row := fmt.Sprintf("%s%s:%s %s %s%s%s%s",
				ansiDim, winLabel, ansiReset, bar, pctStr, rateStr, projStr, rstStr)
			lines = append(lines, clipVisible(row, rowMax))
		}
		firstGroup = false
	}
	return lines
}

func renderQuotaBlock(b *strings.Builder, q *QuotaSnapshot, w int) {
	if q == nil {
		return
	}
	if q.Err != "" && len(q.Groups) == 0 {
		msg := truncate(q.Err, 58)
		line := fmt.Sprintf("%sQuota: unavailable (%s)%s", ansiDim, msg, ansiReset)
		b.WriteString(clipVisible(line, w) + "\n")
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
		label := quotaGroupLabel(g.Name)
		prefix := fmt.Sprintf("Quota (%s)  ", label)
		indent := strings.Repeat(" ", len(prefix))

		buckets := orderedQuotaBuckets(g.Buckets)
		for i, bk := range buckets {
			lead := indent
			if i == 0 {
				lead = ansiDim + prefix + ansiReset
			}

			winLabel := "Wk"
			if bk.Window == Window5h {
				winLabel = "5h"
			}

			usedInt := int(bk.UsedPct + 0.5)
			color := quotaColor(bk.UsedPct)
			bar := renderQuotaBar(usedInt, 10)
			pctStr := fmt.Sprintf("%s%4s%s", color, fmt.Sprintf("%.0f%%", bk.UsedPct), ansiReset)

			var rateStr string
			if bk.BurnRatePerHour <= 0 {
				rateStr = ansiDim + "   idle  " + ansiReset
			} else if bk.Window == WindowWeekly {
				rateStr = fmt.Sprintf(" %6.1f%%/d", bk.BurnRatePerHour*24)
			} else {
				rateStr = fmt.Sprintf(" %6.1f%%/h", bk.BurnRatePerHour)
			}

			var projStr string
			if bk.WillExhaust {
				pColor := ansiYellow
				if (bk.Window == Window5h && bk.TimeToEmpty < 30*time.Minute) ||
					(bk.Window == WindowWeekly && bk.TimeToEmpty < 12*time.Hour) {
					pColor = ansiBold + ansiRed
				}
				projStr = fmt.Sprintf("%s%-12s%s", pColor, "empty ~"+formatDurationShort(bk.TimeToEmpty), ansiReset)
			} else if bk.ResetTime.IsZero() {
				projStr = ansiDim + fmt.Sprintf("%-8s", "unused") + ansiReset
			} else {
				projStr = ansiDim + fmt.Sprintf("proj %2.0f%%", bk.ProjectedEndPct) + ansiReset
			}

			rstStr := ""
			if !bk.ResetTime.IsZero() && bk.TimeUntilReset > 0 {
				rstStr = fmt.Sprintf("  %srst %s%s", ansiDim, formatDurationShort(bk.TimeUntilReset), ansiReset)
			}

			lineStale := ""
			if firstGroup && i == 0 && staleTag != "" {
				lineStale = staleTag
			}

			line := fmt.Sprintf("%s%s%s:%s %s%s%s  %s%s%s",
				lead, ansiDim, winLabel, ansiReset, bar, pctStr, rateStr, projStr, rstStr, lineStale)
			b.WriteString(clipVisible(line, w) + "\n")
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
	for _, b := range buckets {
		if b.Window == Window5h {
			out = append(out, b)
		}
	}
	for _, b := range buckets {
		if b.Window != Window5h {
			out = append(out, b)
		}
	}
	return out
}

func quotaColor(usedPct float64) string {
	switch {
	case usedPct >= 85:
		return ansiRed
	case usedPct >= 60:
		return ansiYellow
	default:
		return ansiGreen
	}
}

func renderQuotaBar(pct, width int) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := (pct * width) / 100
	color := quotaColor(float64(pct))
	return color + strings.Repeat("█", filled) + ansiGrey + strings.Repeat("░", width-filled) + ansiReset
}

func formatDurationShort(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		h := int(d.Hours())
		m := int(d.Minutes()) % 60
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	days := int(d.Hours()) / 24
	h := int(d.Hours()) % 24
	return fmt.Sprintf("%dd%dh", days, h)
}
