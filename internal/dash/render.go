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
	fmt.Fprintf(&b,
		"%sWorkers:%s %s%d active%s / %d total   %sTools:%s %d   %sTokens:%s %s (%d%% cache)\n",
		ansiDim, ansiReset,
		ansiCyan+ansiBold, s.ActiveWorkers, ansiReset, s.TotalWorkers,
		ansiDim, ansiReset, s.TotalToolCalls,
		ansiDim, ansiReset, formatTokens(totalTok), cachePct,
	)

	// Activity sparkline + cache bar
	spark := renderSparkline(s.ActivityBuckets)
	cacheBar := renderBar(cachePct, 14)
	fmt.Fprintf(&b, "%sActivity (10m):%s %s%s%s   %sCache:%s %s %d%%\n",
		ansiDim, ansiReset, ansiCyan, spark, ansiReset,
		ansiDim, ansiReset, cacheBar, cachePct,
	)
	b.WriteString(ansiGrey + strings.Repeat("─", minInt(w, 96)) + ansiReset + "\n")

	// Agents table
	if len(s.Agents) == 0 {
		b.WriteString(ansiDim + "  Waiting for Chief of Staff / local /swarm activity...\n" + ansiReset)
	} else {
		fmt.Fprintf(&b, "%s%-15s %-10s %-14s %5s %7s %-22s %5s%s\n",
			ansiDim, "AGENT", "STATE", "MODEL", "TOOLS", "TOKENS", "LAST ACTION", "AGE", ansiReset)
		for _, a := range s.Agents {
			name := truncate(a.Name, 15)
			stateStr := renderStateBadge(a.State)
			model := truncate(friendlyModel(a.Model), 14)
			toks := formatTokens(a.InputTokens + a.OutputTokens)
			action := a.LastAction
			if action == "" {
				action = "—"
			}
			action = truncate(action, 22)
			age := formatAge(s.GeneratedAt, a.LastActivity)

			// Note: stateStr includes ANSI codes, so pad plain label inside renderStateBadge.
			fmt.Fprintf(&b, "%-15s %s %-14s %5d %7s %-22s %5s\n",
				name, stateStr, model, a.ToolCalls, toks, action, age)
		}
	}

	// Recent events feed
	if len(s.RecentEvents) > 0 {
		b.WriteString(ansiGrey + strings.Repeat("─", minInt(w, 96)) + ansiReset + "\n")
		b.WriteString(ansiDim + "RECENT EVENTS" + ansiReset + "\n")
		for _, ev := range s.RecentEvents {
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
