package web

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// RiskClass constants for PendingApproval.
const (
	RiskLow      = "low"
	RiskMedium   = "medium"
	RiskHigh     = "high"
	RiskCritical = "critical"
)

// ApprovalSummary holds the intent-first plain-English breakdown of a PendingApproval.
type ApprovalSummary struct {
	Action     string `json:"action"`
	Target     string `json:"target"`
	RiskClass  string `json:"risk_class"`
	Trigger    string `json:"trigger"`
	RawContext string `json:"raw_context,omitempty"`
}

var (
	rePRRef          = regexp.MustCompile(`(?i)\bPR\s*#?(\d+)\b`)
	reTriageTitle    = regexp.MustCompile(`(?i)^\[triage\]\s*approve\s+([^\s#]+)\s+#(\d+)\s*\(([^)]+)\)`)
	reGitPushBranch  = regexp.MustCompile(`(?i)\bgit\s+push(?:\s+(?:-[a-zA-Z0-9-]+|--[a-zA-Z0-9-]+))*\s+(?:origin|upstream)\s+([a-zA-Z0-9._/-]+)`)
	reCardLinePrefix = regexp.MustCompile(`^\s*\d+\.\s*`)
)

// PopulateApprovalIntent fills Action, Target, RiskClass, Trigger, and RawContext
// on ap when not already set.
func PopulateApprovalIntent(ap *PendingApproval) {
	if ap == nil {
		return
	}
	sum := SummariseApproval(*ap)
	if strings.TrimSpace(ap.Action) == "" {
		ap.Action = sum.Action
	}
	if strings.TrimSpace(ap.Target) == "" {
		ap.Target = sum.Target
	}
	if strings.TrimSpace(ap.RiskClass) == "" {
		ap.RiskClass = sum.RiskClass
	}
	if strings.TrimSpace(ap.Trigger) == "" {
		ap.Trigger = sum.Trigger
	}
	if strings.TrimSpace(ap.RawContext) == "" {
		ap.RawContext = sum.RawContext
	}
}

// SummariseApproval parses an approval payload (PreToolUse, Escalation Card,
// PM triage, or rex_osc interactive prompt) into concise intent-first fields.
func SummariseApproval(ap PendingApproval) ApprovalSummary {
	rawCtx := buildRawContext(ap)
	target := formatApprovalTarget(ap)
	title := strings.TrimSpace(ap.Title)
	summary := strings.TrimSpace(ap.Summary)
	excerpt := strings.TrimSpace(ap.Excerpt)
	combined := strings.TrimSpace(strings.Join([]string{title, summary, excerpt}, "\n"))

	var sum ApprovalSummary
	switch {
	case isPMTriageApproval(ap):
		sum = summarisePMTriage(ap, target)
	case ap.Channel == ChannelEscalation || strings.EqualFold(ap.Kind, "escalation"):
		sum = summariseEscalationCard(ap, target)
	case strings.HasPrefix(strings.ToLower(title), "pretooluse") || ap.Channel == ChannelIPC:
		sum = summarisePreToolUse(ap, target)
	default:
		sum = summariseRexOSC(ap, target)
	}

	if sum.Action == "" {
		sum.Action = truncateRunes(firstNonEmpty(firstLine(title), firstLine(summary), "Approve action in "+firstNonEmpty(ap.Session, "session")), 100)
	}
	if sum.Target == "" {
		sum.Target = target
	}
	if sum.Trigger == "" {
		sum.Trigger = truncateRunes(firstNonEmpty(firstLine(summary), "Policy or interactive gate"), 140)
	}
	if sum.RiskClass == "" {
		sum.RiskClass = classifyApprovalRisk(ap, combined, sum.Trigger)
	}
	sum.RawContext = rawCtx
	return sum
}

// FormatPushNotification returns a concise, intent-first title and body for Web Push.
// It never emits raw multi-line terminal captures or LLM dumps.
func FormatPushNotification(ap PendingApproval) (string, string) {
	sum := SummariseApproval(ap)
	action := firstNonEmpty(strings.TrimSpace(ap.Action), sum.Action)
	target := firstNonEmpty(strings.TrimSpace(ap.Target), sum.Target)
	trigger := firstNonEmpty(strings.TrimSpace(ap.Trigger), sum.Trigger)
	risk := firstNonEmpty(strings.TrimSpace(ap.RiskClass), sum.RiskClass)

	title := action
	if sess := strings.TrimSpace(ap.Session); sess != "" && !strings.Contains(strings.ToLower(action), strings.ToLower(sess)) {
		title = fmt.Sprintf("[%s] %s", sess, action)
	}
	title = truncateRunes(oneLine(title), 100)

	var parts []string
	if risk != "" {
		parts = append(parts, strings.ToUpper(risk))
	}
	if target != "" {
		parts = append(parts, target)
	}
	if trigger != "" && !strings.EqualFold(trigger, action) {
		parts = append(parts, trigger)
	}
	body := truncateRunes(oneLine(strings.Join(parts, " · ")), 180)
	if body == "" {
		body = "Tap to review and approve or deny."
	}
	return title, body
}

func isPMTriageApproval(ap PendingApproval) bool {
	lowerTitle := strings.ToLower(strings.TrimSpace(ap.Title))
	return strings.HasPrefix(lowerTitle, "[triage]") || strings.EqualFold(strings.TrimSpace(ap.BlockID), "triage")
}

func summarisePMTriage(ap PendingApproval, defaultTarget string) ApprovalSummary {
	title := strings.TrimSpace(ap.Title)
	action := "Approve external issue triage"
	target := defaultTarget
	if m := reTriageTitle.FindStringSubmatch(title); len(m) == 4 {
		repo, num, kind := m[1], m[2], strings.ToLower(strings.TrimSpace(m[3]))
		action = fmt.Sprintf("Approve external %s triage for %s #%s", kind, repo, num)
		target = fmt.Sprintf("%s #%s", repo, num)
		if sess := strings.TrimSpace(ap.Session); sess != "" {
			target += " (" + sess + ")"
		}
	} else if title != "" {
		action = truncateRunes(strings.TrimPrefix(title, "[Triage] "), 100)
	}
	trigger := truncateRunes(firstNonEmpty(firstLine(ap.Summary), "External contributor triage gate"), 140)
	risk := RiskMedium
	lowerSum := strings.ToLower(ap.Summary)
	if strings.Contains(lowerSum, "untrusted") || strings.Contains(lowerSum, "suspicious") || strings.Contains(lowerSum, "security") {
		risk = RiskHigh
	}
	return ApprovalSummary{Action: action, Target: target, RiskClass: risk, Trigger: trigger}
}

func summariseEscalationCard(ap PendingApproval, defaultTarget string) ApprovalSummary {
	var why, blast, decision string
	for _, rawLine := range strings.Split(ap.Summary, "\n") {
		line := strings.TrimSpace(reCardLinePrefix.ReplaceAllString(rawLine, ""))
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "why this needs your approval:"):
			why = strings.TrimSpace(line[len("why this needs your approval:"):])
		case strings.HasPrefix(lower, "blast radius:"):
			blast = strings.TrimSpace(line[len("blast radius:"):])
		case strings.HasPrefix(lower, "decision needed"):
			if _, after, ok := strings.Cut(line, ":"); ok {
				decision = strings.TrimSpace(after)
			}
		}
	}

	action := ""
	if m := rePRRef.FindStringSubmatch(ap.Summary); len(m) == 2 {
		if strings.Contains(strings.ToLower(ap.Summary), "merge") || strings.Contains(strings.ToLower(decision), "approve") {
			action = fmt.Sprintf("Approve PR #%s merge", m[1])
		} else {
			action = fmt.Sprintf("Review escalated PR #%s", m[1])
		}
	}
	if action == "" {
		cleanDecision := strings.TrimSpace(decision)
		cleanFirst := cleanEscalationPrefix(firstLine(ap.Summary))
		action = truncateRunes(firstNonEmpty(cleanDecision, cleanFirst, strings.TrimSpace(ap.Title), "Review CTO escalation"), 100)
	}

	target := truncateRunes(firstNonEmpty(blast, defaultTarget), 140)
	trigger := truncateRunes(firstNonEmpty(why, cleanEscalationPrefix(firstLine(ap.Summary)), "CTO escalation"), 140)
	risk := classifyApprovalRisk(ap, ap.Title+"\n"+ap.Summary, trigger)
	return ApprovalSummary{Action: action, Target: target, RiskClass: risk, Trigger: trigger}
}

func summarisePreToolUse(ap PendingApproval, defaultTarget string) ApprovalSummary {
	title := strings.TrimSpace(ap.Title)
	toolName := strings.TrimSpace(strings.TrimPrefix(title, "PreToolUse"))
	toolName = strings.TrimSpace(strings.TrimPrefix(toolName, ":"))
	combined := strings.TrimSpace(ap.Summary + "\n" + ap.Excerpt)
	lowerCombined := strings.ToLower(combined)

	var action string
	switch {
	case strings.Contains(lowerCombined, "git push"):
		if m := reGitPushBranch.FindStringSubmatch(combined); len(m) == 2 {
			action = fmt.Sprintf("Run git push on branch %s", m[1])
		} else {
			action = "Run git push"
		}
	case strings.Contains(lowerCombined, "gh pr merge"):
		if m := rePRRef.FindStringSubmatch(combined); len(m) == 2 {
			action = fmt.Sprintf("Approve PR #%s merge", m[1])
		} else {
			action = "Run gh pr merge"
		}
	case toolName != "" && !strings.EqualFold(toolName, title):
		sess := firstNonEmpty(strings.TrimSpace(ap.Session), "session")
		action = fmt.Sprintf("Allow %s in %s", toolName, sess)
	default:
		action = truncateRunes(firstNonEmpty(title, "Allow tool execution in "+firstNonEmpty(ap.Session, "session")), 100)
	}

	trigger := truncateRunes(firstNonEmpty(firstLine(ap.Summary), "PreToolUse policy gate"), 140)
	risk := classifyApprovalRisk(ap, title+"\n"+combined, trigger)
	return ApprovalSummary{Action: truncateRunes(action, 100), Target: defaultTarget, RiskClass: risk, Trigger: trigger}
}

func summariseRexOSC(ap PendingApproval, defaultTarget string) ApprovalSummary {
	sess := firstNonEmpty(strings.TrimSpace(ap.Session), "session")
	appLabel := firstNonEmpty(strings.TrimSpace(ap.App), "terminal")
	combined := strings.TrimSpace(ap.Title + "\n" + ap.Summary + "\n" + ap.Excerpt)
	lowerCombined := strings.ToLower(combined)

	var action, trigger string
	switch strings.ToLower(strings.TrimSpace(ap.Kind)) {
	case "auth":
		action = fmt.Sprintf("Authenticate session %s", sess)
		trigger = fmt.Sprintf("Interactive auth prompt (%s)", appLabel)
	case "question":
		action = truncateRunes(firstNonEmpty(firstLine(ap.Title), firstLine(ap.Summary), "Answer agent question in "+sess), 100)
		trigger = truncateRunes(firstNonEmpty(firstLine(ap.Summary), fmt.Sprintf("Agent waiting for input (%s)", appLabel)), 140)
	default:
		switch {
		case strings.Contains(lowerCombined, "git push"):
			if m := reGitPushBranch.FindStringSubmatch(combined); len(m) == 2 {
				action = fmt.Sprintf("Run git push on branch %s", m[1])
			} else {
				action = "Run git push"
			}
		case strings.Contains(lowerCombined, "gh pr merge"):
			if m := rePRRef.FindStringSubmatch(combined); len(m) == 2 {
				action = fmt.Sprintf("Approve PR #%s merge", m[1])
			} else {
				action = "Run gh pr merge"
			}
		default:
			t := strings.TrimSpace(ap.Title)
			if strings.HasPrefix(strings.ToLower(t), "blocked in ") {
				t = ""
			}
			action = truncateRunes(firstNonEmpty(t, firstLine(ap.Summary), fmt.Sprintf("Allow tool execution in %s", sess)), 100)
		}
		trigger = truncateRunes(firstNonEmpty(firstLine(ap.Summary), fmt.Sprintf("Interactive permission prompt (%s)", appLabel)), 140)
	}

	risk := classifyApprovalRisk(ap, combined, trigger)
	return ApprovalSummary{Action: action, Target: defaultTarget, RiskClass: risk, Trigger: trigger}
}

func classifyApprovalRisk(ap PendingApproval, text, trigger string) string {
	lower := strings.ToLower(text + "\n" + trigger)
	switch {
	case strings.Contains(lower, "rm -rf"),
		strings.Contains(lower, "--force"),
		strings.Contains(lower, "reset --hard"),
		strings.Contains(lower, "drop table"),
		strings.Contains(lower, "secret"),
		strings.Contains(lower, "credential"),
		strings.Contains(lower, "private key"),
		strings.Contains(lower, "critical"):
		return RiskCritical
	case strings.EqualFold(ap.Kind, "auth"),
		strings.Contains(lower, "git push"),
		strings.Contains(lower, "gh pr merge"),
		strings.Contains(lower, "security"),
		strings.Contains(lower, "infra/ci"),
		strings.Contains(lower, "breaking"),
		strings.Contains(lower, "human-approval"),
		strings.Contains(lower, "production"):
		return RiskHigh
	case strings.EqualFold(ap.Kind, "permission"),
		strings.EqualFold(ap.Kind, "escalation"),
		strings.EqualFold(ap.Kind, "question"):
		return RiskMedium
	default:
		return RiskLow
	}
}

func formatApprovalTarget(ap PendingApproval) string {
	var parts []string
	host := strings.TrimSpace(ap.Host)
	sess := strings.TrimSpace(ap.Session)
	if host != "" && sess != "" {
		parts = append(parts, host+"/"+sess)
	} else if sess != "" {
		parts = append(parts, sess)
	} else if host != "" {
		parts = append(parts, host)
	}
	if blk := strings.TrimSpace(ap.BlockID); blk != "" {
		parts = append(parts, "pane "+blk)
	}
	if sha := strings.TrimSpace(ap.HeadSHA); sha != "" {
		if len(sha) > 7 {
			sha = sha[:7]
		}
		parts = append(parts, "head "+sha)
	}
	return strings.Join(parts, " · ")
}

func buildRawContext(ap PendingApproval) string {
	sum := strings.TrimSpace(ap.Summary)
	exc := strings.TrimSpace(ap.Excerpt)
	switch {
	case sum != "" && exc != "" && sum != exc:
		return sum + "\n\n" + exc
	case exc != "":
		return exc
	case strings.Contains(sum, "\n") || utf8.RuneCountInString(sum) > 120:
		return sum
	default:
		return ""
	}
}

func cleanEscalationPrefix(s string) string {
	s = strings.TrimSpace(s)
	for _, p := range []string{"[escalate]", "[approval]", "[blocked]"} {
		if len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
			s = strings.TrimSpace(s[len(p):])
		}
	}
	return s
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}
