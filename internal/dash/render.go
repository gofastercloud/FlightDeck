package dash

import (
	"fmt"
	"strings"
	"time"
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
)

var sparkBlocks = []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}

// RenderOptions configures terminal layout for Render.
type RenderOptions struct {
	Session      string
	Width        int
	BlinktActive bool
}

// Render formats a Snapshot as a clean ANSI dashboard string.
func Render(s Snapshot, opts RenderOptions) string {
	w := opts.Width
	if w < 60 {
		w = 80
	}
	var b strings.Builder

	// Header
	title := opts.Session
	if title == "" {
		title = "FlightDeck"
	}
	blinktBadge := ansiGrey + "blinkt:off" + ansiReset
	if opts.BlinktActive {
		blinktBadge = ansiGreen + "● blinkt" + ansiReset
	}

	fmt.Fprintf(&b, "%s%sAGENTS%s  %s%s%s", ansiBold, ansiCyan, ansiReset, ansiBold, title, ansiReset)
	if s.SwarmTitle != "" {
		fmt.Fprintf(&b, "  %s[%s]%s", ansiMagenta, truncate(s.SwarmTitle, 24), ansiReset)
	}
	fmt.Fprintf(&b, "  •  %s  •  %s\n", blinktBadge, s.GeneratedAt.Format("15:04:05"))
	if s.SwarmGoal != "" {
		fmt.Fprintf(&b, "%sGoal: %s%s\n", ansiDim, truncate(s.SwarmGoal, minInt(w, 96)-6), ansiReset)
	}
	b.WriteString(ansiGrey + strings.Repeat("─", minInt(w, 96)) + ansiReset + "\n")

	// KPI summary row
	totalTok := s.TotalInput + s.TotalOutput
	cachePct := 0
	if s.TotalInput > 0 {
		cachePct = int((s.TotalCacheRead * 100) / s.TotalInput)
		if cachePct > 100 {
			cachePct = 100
		}
	}
	extStr := ""
	if s.ExternalSessions > 0 {
		if s.ExternalActive > 0 {
			extStr = fmt.Sprintf("  %s(+%d ext, %d act)%s", ansiDim, s.ExternalSessions, s.ExternalActive, ansiReset)
		} else {
			extStr = fmt.Sprintf("  %s(+%d ext)%s", ansiDim, s.ExternalSessions, ansiReset)
		}
	}
	waitStr := ""
	if s.WaitingWorkers > 0 {
		waitStr = fmt.Sprintf(" · %s%d waiting%s", ansiYellow, s.WaitingWorkers, ansiReset)
	}
	fmt.Fprintf(&b,
		"%sWorkers:%s %s%d working%s%s / %d total   %sTools:%s %d   %sTokens:%s %s (%d%% cache)%s\n",
		ansiDim, ansiReset,
		ansiCyan+ansiBold, s.ActiveWorkers, ansiReset, waitStr, s.TotalWorkers,
		ansiDim, ansiReset, s.TotalToolCalls,
		ansiDim, ansiReset, formatTokens(totalTok), cachePct, extStr,
	)

	// Activity sparkline + cache bar
	spark := renderSparkline(s.ActivityBuckets)
	cacheBar := renderBar(cachePct, 14)
	fmt.Fprintf(&b, "%sActivity (10m):%s %s%s%s   %sCache:%s %s %d%%\n",
		ansiDim, ansiReset, ansiCyan, spark, ansiReset,
		ansiDim, ansiReset, cacheBar, cachePct,
	)
	if s.Quota != nil {
		renderQuotaBlock(&b, s.Quota)
	}
	b.WriteString(ansiGrey + strings.Repeat("─", minInt(w, 96)) + ansiReset + "\n")

	// Agents table
	if len(s.Agents) == 0 {
		b.WriteString(ansiDim + "  Waiting for Chief of Staff / local /swarm activity...\n" + ansiReset)
	} else {
		hasCTO := false
		for _, a := range s.Agents {
			if a.Role == "cto" {
				hasCTO = true
				break
			}
		}
		fmt.Fprintf(&b, "%s%-15s %-10s %-14s %5s %7s %-22s %5s%s\n",
			ansiDim, "AGENT", "STATE", "MODEL", "TOOLS", "TOKENS", "LAST ACTION", "AGE", ansiReset)
		for _, a := range s.Agents {
			displayName := a.Name
			if hasCTO && a.Role == "worker" {
				displayName = "  " + a.Name
			}
			name := truncate(displayName, 15)
			stateStr := renderStateBadge(a.State)
			model := truncate(friendlyModel(a.Model), 14)
			toks := formatTokens(a.InputTokens + a.OutputTokens)
			action := a.LastAction
			if a.State != StateWorking && a.Task != "" {
				action = a.Task
			}
			if action == "" {
				action = "—"
			}
			if a.UnreadBoard > 0 {
				action = fmt.Sprintf("[*%d] %s", a.UnreadBoard, action)
			}
			action = truncate(action, 22)
			age := formatAge(s.GeneratedAt, a.LastActivity)

			// Note: stateStr includes ANSI codes, so pad plain label inside renderStateBadge.
			fmt.Fprintf(&b, "%-15s %s %-14s %5d %7s %-22s %5s\n",
				name, stateStr, model, a.ToolCalls, toks, action, age)
		}
	}

	// Swarm board feed
	if len(s.BoardPosts) > 0 {
		b.WriteString(ansiGrey + strings.Repeat("─", minInt(w, 96)) + ansiReset + "\n")
		fmt.Fprintf(&b, "%sSWARM BOARD (#%d)%s\n", ansiDim, s.BoardHead, ansiReset)
		lineMax := minInt(w, 96)
		for _, p := range s.BoardPosts {
			seqStr := fmt.Sprintf("%d", p.Seq)
			hhmm := "--:--"
			if !p.Time.IsZero() {
				hhmm = p.Time.Format("15:04")
			}
			prefixLen := 3 + len(seqStr) + 2 + 5 + 2 + 14 + 2
			summaryMax := maxInt(10, lineMax-prefixLen)
			fmt.Fprintf(&b, "  %s#%s%s  %s%s%s  %s%-14s%s  %s\n",
				ansiMagenta, seqStr, ansiReset,
				ansiGrey, hhmm, ansiReset,
				ansiCyan, truncate(p.Agent, 14), ansiReset,
				truncate(p.Summary, summaryMax),
			)
		}
	}

	// Recent events feed
	if len(s.RecentEvents) > 0 {
		events := s.RecentEvents
		if len(s.BoardPosts) > 0 && len(events) > 4 {
			events = events[:4]
		}
		b.WriteString(ansiGrey + strings.Repeat("─", minInt(w, 96)) + ansiReset + "\n")
		b.WriteString(ansiDim + "RECENT EVENTS" + ansiReset + "\n")
		for _, ev := range events {
			fmt.Fprintf(&b, "  %s%s%s  %s%-14s%s  %s\n",
				ansiGrey, ev.Time.Local().Format("15:04:05"), ansiReset,
				ansiCyan, truncate(ev.Agent, 14), ansiReset,
				truncate(ev.Summary, maxInt(20, w-28)),
			)
		}
	}

	return b.String()
}

func renderStateBadge(s AgentState) string {
	switch s {
	case StateWorking:
		return ansiBlue + ansiBold + "● WORKING " + ansiReset
	case StateWaiting:
		return ansiYellow + ansiBold + "◐ WAITING " + ansiReset
	case StateKilled:
		return ansiGrey + "✕ KILLED  " + ansiReset
	case StateError:
		return ansiRed + ansiBold + "✕ ERROR   " + ansiReset
	default:
		return ansiGreen + "✓ IDLE    " + ansiReset
	}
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

func renderQuotaBlock(b *strings.Builder, q *QuotaSnapshot) {
	if q == nil {
		return
	}
	if q.Err != "" && len(q.Groups) == 0 {
		msg := truncate(q.Err, 58)
		fmt.Fprintf(b, "%sQuota: unavailable (%s)%s\n", ansiDim, msg, ansiReset)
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

			fmt.Fprintf(b, "%s%s%s:%s %s%s%s  %s%s%s\n",
				lead, ansiDim, winLabel, ansiReset, bar, pctStr, rateStr, projStr, rstStr, lineStale)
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
