package fleet

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	// DefaultPromptReadyTimeout is the bounded wait for an orchestrator pane
	// to boot to an idle prompt after `bsq up`.
	DefaultPromptReadyTimeout = 45 * time.Second
	// DefaultPromptReadyPollInterval is the polling cadence while waiting for
	// a booted, idle orchestrator prompt.
	DefaultPromptReadyPollInterval = 2 * time.Second
	// DefaultRolloutResumeMaxBytes caps the Rollout Resume Capsule below ~4k tokens.
	DefaultRolloutResumeMaxBytes = int(bsq.DefaultResetBriefingMaxBytes)

	rolloutTruncateMarker = "\n... [truncated]"
)

// RolloutResumeCapsule holds pre-teardown state and a <4k-token prompt capsule
// used to auto-resume active PM or CoS sessions after rollout restart.
type RolloutResumeCapsule struct {
	Host             string   `json:"host"`
	Project          string   `json:"project"`
	Milestone        string   `json:"milestone,omitempty"`
	PreviousMode     string   `json:"previous_mode"`
	PMMode           bool     `json:"pm_mode"`
	TargetSession    string   `json:"target_session,omitempty"`
	Sessions         []string `json:"sessions,omitempty"`
	Workspace        string   `json:"workspace,omitempty"`
	Repos            []string `json:"repos,omitempty"`
	DispatchedIssues []string `json:"dispatched_issues,omitempty"`
	UnreadMessages   []string `json:"unread_messages,omitempty"`
	WIPSummary       string   `json:"wip_summary,omitempty"`
	HasActiveWork    bool     `json:"has_active_work"`
	Content          string   `json:"content"`
	ByteLen          int      `json:"byte_len"`
	MaxBytes         int      `json:"max_bytes"`
	Truncated        bool     `json:"truncated,omitempty"`
}

// RolloutResumeCapsuleOptions configures BuildRolloutResumeCapsule.
type RolloutResumeCapsuleOptions struct {
	Host             string
	Project          string
	Milestone        string
	PreviousMode     string
	PMMode           bool
	TargetSession    string
	Sessions         []string
	Workspace        string
	Repos            []string
	DispatchedIssues []string
	UnreadMessages   []string
	WIPSummary       string
	MaxBytes         int
}

// BuildRolloutResumeCapsule assembles a deterministic, <4k-token post-rollout
// resume capsule and reports whether active/in-flight work exists to resume.
func BuildRolloutResumeCapsule(opts RolloutResumeCapsuleOptions) RolloutResumeCapsule {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultRolloutResumeMaxBytes
	}
	prevMode := strings.TrimSpace(opts.PreviousMode)
	if prevMode == "" {
		if opts.PMMode {
			prevMode = "pm"
		} else {
			prevMode = "standalone"
		}
	}

	issues := cleanNonEmptyLines(opts.DispatchedIssues)
	unread := cleanNonEmptyLines(opts.UnreadMessages)
	wip := strings.TrimSpace(opts.WIPSummary)
	hasActive := len(issues) > 0 || len(unread) > 0 || wip != ""

	capOut := RolloutResumeCapsule{
		Host:             cmp.Or(strings.TrimSpace(opts.Host), "local"),
		Project:          strings.TrimSpace(opts.Project),
		Milestone:        strings.TrimSpace(opts.Milestone),
		PreviousMode:     prevMode,
		PMMode:           opts.PMMode,
		TargetSession:    strings.TrimSpace(opts.TargetSession),
		Sessions:         append([]string(nil), opts.Sessions...),
		Workspace:        strings.TrimSpace(opts.Workspace),
		Repos:            append([]string(nil), opts.Repos...),
		DispatchedIssues: issues,
		UnreadMessages:   unread,
		WIPSummary:       wip,
		HasActiveWork:    hasActive,
		MaxBytes:         maxBytes,
	}

	if !hasActive {
		return capOut
	}

	var sections []string
	var hdr strings.Builder
	fmt.Fprintf(&hdr, "[bsq rollout-resume] Post-rollout auto-resume for project %s", emptyDash(capOut.Project))
	fmt.Fprintf(&hdr, "\n- Host: %s | Mode: %s | Target: %s", capOut.Host, capOut.PreviousMode, emptyDash(capOut.TargetSession))
	if capOut.Milestone != "" {
		fmt.Fprintf(&hdr, "\n- Active Milestone: %s", capOut.Milestone)
	}
	if capOut.Workspace != "" {
		fmt.Fprintf(&hdr, "\n- Workspace: %s", capOut.Workspace)
	}
	if len(capOut.Repos) > 0 {
		fmt.Fprintf(&hdr, "\n- Repos: %s", strings.Join(capOut.Repos, ", "))
	}
	if len(capOut.Sessions) > 0 {
		fmt.Fprintf(&hdr, "\n- Previous Sessions: %s", strings.Join(capOut.Sessions, ", "))
	}
	sections = append(sections, hdr.String())

	if len(issues) > 0 {
		var sb strings.Builder
		sb.WriteString("## Open Dispatched Issues\n")
		for _, item := range issues {
			fmt.Fprintf(&sb, "- %s\n", item)
		}
		sections = append(sections, strings.TrimRight(sb.String(), "\n"))
	}

	if len(unread) > 0 {
		var sb strings.Builder
		sb.WriteString("## Unread Fleet Board Messages\n")
		for _, msg := range unread {
			fmt.Fprintf(&sb, "- %s\n", msg)
		}
		sections = append(sections, strings.TrimRight(sb.String(), "\n"))
	}

	if wip != "" {
		sections = append(sections, "## Active Work-In-Progress\n"+wip)
	}

	sections = append(sections, "Resume active work from this post-rollout context without waiting for manual nudges.")

	joined := strings.Join(sections, "\n\n")
	bounded, truncated := truncateUTF8Bytes(joined, maxBytes)
	capOut.Content = bounded
	capOut.ByteLen = len(bounded)
	capOut.Truncated = truncated
	return capOut
}

func detectProjectPMMode(deps FleetRolloutDeps, host, project string, sessions []FleetSession) (bool, string) {
	pmPrefix := "BS-PM-" + project
	for _, s := range sessions {
		if strings.EqualFold(strings.TrimSpace(s.Role), "pm") ||
			strings.EqualFold(strings.TrimSpace(s.Session), pmPrefix) ||
			strings.HasPrefix(s.Session, "BS-PM-") {
			return true, "pm"
		}
	}
	if deps.HasProjectEnv != nil && deps.HasProjectEnv(host, project) {
		return true, "pm"
	}
	return false, "standalone"
}

func captureProjectResumeCapsule(deps FleetRolloutDeps, p FleetRolloutProject, sessions []FleetSession) RolloutResumeCapsule {
	var issues []string
	var milestone string
	if deps.ListDispatchedIssues != nil {
		if gotIssues, gotMilestone, err := deps.ListDispatchedIssues(p.Host, p.Project, p.Workspace, p.Repos); err == nil {
			issues = gotIssues
			milestone = gotMilestone
		}
	}

	var unreadLines []string
	if deps.ReadUnreadBoard != nil && p.TargetSession != "" {
		if msgs, err := deps.ReadUnreadBoard(p.Host, p.Project, p.TargetSession); err == nil {
			for _, m := range msgs {
				if strings.EqualFold(strings.TrimSpace(m.From), p.TargetSession) {
					continue
				}
				text := strings.TrimSpace(m.Text)
				if text == "" {
					continue
				}
				if strings.Contains(text, "Planned bsq rollout to ") || strings.Contains(text, "bsq rollout to ") {
					continue
				}
				unreadLines = append(unreadLines, fmt.Sprintf("#%d %s -> %s: %s", m.Seq, emptyDash(m.From), emptyDash(m.To), singleLineText(text, 240)))
			}
		}
	}

	var wipParts []string
	if deps.BuildSessionBriefing != nil && p.TargetSession != "" {
		role := p.PreviousMode
		if role == "" {
			if p.PMMode {
				role = "pm"
			} else {
				role = "orchestrator"
			}
		}
		if brief, err := deps.BuildSessionBriefing(p.Host, p.Project, p.TargetSession, role, p.Workspace); err == nil {
			if trimmed := strings.TrimSpace(brief); trimmed != "" {
				wipParts = append(wipParts, trimmed)
			}
		}
	}
	for _, s := range sessions {
		if s.Escalation != "" {
			wipParts = append(wipParts, fmt.Sprintf("Session %s escalation: %s", s.Session, s.Escalation))
		}
		if s.OpenPRs > 0 {
			wipParts = append(wipParts, fmt.Sprintf("Session %s has %d open PR(s)", s.Session, s.OpenPRs))
		}
		if s.WorktreeCount > 0 {
			wipParts = append(wipParts, fmt.Sprintf("Session %s has %d active worktree(s)", s.Session, s.WorktreeCount))
		}
	}

	return BuildRolloutResumeCapsule(RolloutResumeCapsuleOptions{
		Host:             p.Host,
		Project:          p.Project,
		Milestone:        milestone,
		PreviousMode:     p.PreviousMode,
		PMMode:           p.PMMode,
		TargetSession:    p.TargetSession,
		Sessions:         p.Sessions,
		Workspace:        p.Workspace,
		Repos:            p.Repos,
		DispatchedIssues: issues,
		UnreadMessages:   unreadLines,
		WIPSummary:       strings.Join(cleanNonEmptyLines(wipParts), "\n"),
	})
}

func waitForPromptReady(
	ctx context.Context,
	deps FleetRolloutDeps,
	host, project, targetSession string,
	timeout, pollInterval time.Duration,
) error {
	if deps.ProbePromptReady == nil {
		return errors.New("prompt-ready probe is not configured")
	}
	if timeout <= 0 {
		timeout = DefaultPromptReadyTimeout
	}
	if pollInterval <= 0 {
		pollInterval = DefaultPromptReadyPollInterval
	}
	deadline := deps.Now().Add(timeout)
	var lastReason string
	for {
		ready, reason, err := deps.ProbePromptReady(host, project, targetSession)
		if err == nil && ready {
			return nil
		}
		if err != nil {
			lastReason = err.Error()
		} else if reason != "" {
			lastReason = reason
		}
		if !deps.Now().Before(deadline) {
			if lastReason == "" {
				lastReason = "timeout"
			}
			return fmt.Errorf("prompt not ready for %s/%s (%s) after %s: %s", host, project, targetSession, timeout, lastReason)
		}
		if err := deps.Sleep(ctx, pollInterval); err != nil {
			return err
		}
	}
}

func resumeProjectAfterUp(
	ctx context.Context,
	deps FleetRolloutDeps,
	p *FleetRolloutProject,
	capsule RolloutResumeCapsule,
	timeout, pollInterval time.Duration,
) error {
	if p == nil {
		return nil
	}
	if !capsule.HasActiveWork {
		p.ResumeSkippedReason = "no_active_work"
		return nil
	}
	if p.TargetSession == "" {
		p.ResumeSkippedReason = "no_target_session"
		return nil
	}
	if err := waitForPromptReady(ctx, deps, p.Host, p.Project, p.TargetSession, timeout, pollInterval); err != nil {
		p.ResumeSkippedReason = err.Error()
		return err
	}
	if deps.InjectResume == nil {
		err := errors.New("resume injector is not configured")
		p.ResumeSkippedReason = err.Error()
		return err
	}
	if err := deps.InjectResume(p.Host, p.Project, p.TargetSession, capsule.Content); err != nil {
		p.ResumeSkippedReason = err.Error()
		return err
	}
	p.Resumed = true
	return nil
}

func defaultHasProjectEnv(host, project string) bool {
	if strings.TrimSpace(project) == "" {
		return false
	}
	if host == "" || host == "local" {
		p := bsq.ResolveProjectEnvPath(project, "", nil)
		if p == "" {
			return false
		}
		info, err := os.Stat(p)
		return err == nil && !info.IsDir()
	}
	return hasProjectEnvWithClient(context.Background(), nil, host, project)
}

func hasProjectEnvWithClient(ctx context.Context, client *RexRemoteClient, host, project string) bool {
	if strings.TrimSpace(project) == "" {
		return false
	}
	cmd := fmt.Sprintf(`test -f "${XDG_CONFIG_HOME:-$HOME/.config}/bsq/projects/"%s.env`, shellQuote(project))
	_, err := runRemoteRolloutCommand(ctx, client, host, "check-project-env", cmd)
	return err == nil
}

func defaultProbePromptReady(host, project, targetSession string) (bool, string, error) {
	return probePromptReadyWithRunner(&rexFleetRunner{}, host, project, targetSession)
}

func resolveRolloutRexSession(runner FleetRunner, host, project, targetSession string) (string, bool, error) {
	sessions, err := runner.ListSessions(host)
	if err != nil {
		return "", false, err
	}
	for _, s := range sessions {
		if strings.EqualFold(s.Label, targetSession) {
			return s.Label, true, nil
		}
	}
	if project != "" {
		pmLabel := "BS-PM-" + project
		for _, s := range sessions {
			if strings.EqualFold(s.Label, pmLabel) {
				return s.Label, true, nil
			}
		}
	}
	return "", false, nil
}

func probePromptReadyWithRunner(runner FleetRunner, host, project, targetSession string) (bool, string, error) {
	if runner == nil {
		return false, "no_runner", errors.New("fleet runner is nil")
	}
	sessionLabel, found, err := resolveRolloutRexSession(runner, host, project, targetSession)
	if err != nil {
		return false, "list_sessions_failed", err
	}
	if !found {
		return false, "session_not_found", nil
	}
	fs := FleetSession{
		Host:    host,
		Session: sessionLabel,
		Project: project,
		State:   "idle",
	}
	blockTarget := resolveOrchestratorBlockTarget(runner, fs, sessionLabel)
	capOut, err := runner.CapturePane(host, sessionLabel, blockTarget)
	if err != nil {
		return false, "capture_failed", err
	}
	ready, reason := isOrchestratorPaneSafeToWake(capOut)
	return ready, reason, nil
}

func defaultInjectResume(host, project, targetSession, capsule string) error {
	return injectResumeWithRunner(&rexFleetRunner{}, host, project, targetSession, capsule)
}

func injectResumeWithRunner(runner FleetRunner, host, project, targetSession, capsule string) error {
	if runner == nil {
		return errors.New("fleet runner is nil")
	}
	if strings.TrimSpace(capsule) == "" {
		return nil
	}
	sessionLabel := targetSession
	if resolved, found, err := resolveRolloutRexSession(runner, host, project, targetSession); err == nil && found {
		sessionLabel = resolved
	}
	fs := FleetSession{
		Host:    host,
		Session: sessionLabel,
		Project: project,
	}
	blockTarget := resolveOrchestratorBlockTarget(runner, fs, sessionLabel)
	return runner.SendToBlock(host, sessionLabel, blockTarget, capsule)
}

func defaultReadUnreadBoard(host, project, targetSession string) ([]bsq.FleetBoardMessage, error) {
	if strings.TrimSpace(project) == "" || strings.TrimSpace(targetSession) == "" {
		return nil, nil
	}
	if host == "" || host == "local" {
		dir, err := bsq.FleetBoardDir(nil)
		if err != nil {
			return nil, err
		}
		return bsq.ReadUnreadFleetMessagesInDir(dir, project, targetSession, false)
	}
	return readUnreadBoardWithClient(context.Background(), nil, host, project, targetSession)
}

func readUnreadBoardWithClient(ctx context.Context, client *RexRemoteClient, host, project, targetSession string) ([]bsq.FleetBoardMessage, error) {
	cmd := fmt.Sprintf("BSQ_SESSION=%s bsq fleet read --project %s --unread --json", shellQuote(targetSession), shellQuote(project))
	res, err := runRemoteRolloutCommand(ctx, client, host, "read-unread-board", cmd)
	if err != nil {
		return nil, err
	}
	var msgs []bsq.FleetBoardMessage
	if len(strings.TrimSpace(string(res.Stdout))) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(res.Stdout, &msgs); err != nil {
		return nil, err
	}
	return msgs, nil
}

func defaultListDispatchedIssues(host, project, workspace string, repos []string) ([]string, string, error) {
	if host != "" && host != "local" {
		return listDispatchedIssuesWithClient(context.Background(), nil, host, workspace, repos)
	}
	return listDispatchedIssuesLocal(workspace, repos)
}

type ghDispatchedIssue struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Milestone *struct {
		Title string `json:"title"`
	} `json:"milestone,omitempty"`
}

func listDispatchedIssuesLocal(workspace string, repos []string) ([]string, string, error) {
	var all []string
	var milestone string
	if len(repos) > 0 {
		sortedRepos := append([]string(nil), repos...)
		sort.Strings(sortedRepos)
		for _, repo := range sortedRepos {
			if strings.TrimSpace(repo) == "" {
				continue
			}
			cmd := exec.Command("gh", "issue", "list", "-R", repo, "--label", "dispatched", "--state", "open", "--limit", "10", "--json", "number,title,milestone")
			out, err := cmd.Output()
			if err != nil {
				continue
			}
			issues, ms := parseDispatchedIssuesJSON(repo, out)
			all = append(all, issues...)
			if milestone == "" && ms != "" {
				milestone = ms
			}
		}
		return all, milestone, nil
	}
	if strings.TrimSpace(workspace) == "" {
		return nil, "", nil
	}
	cmd := exec.Command("gh", "issue", "list", "--label", "dispatched", "--state", "open", "--limit", "10", "--json", "number,title,milestone")
	cmd.Dir = workspace
	out, err := cmd.Output()
	if err != nil {
		return nil, "", err
	}
	issues, ms := parseDispatchedIssuesJSON("", out)
	return issues, ms, nil
}

func listDispatchedIssuesWithClient(ctx context.Context, client *RexRemoteClient, host, workspace string, repos []string) ([]string, string, error) {
	if len(repos) > 0 {
		var all []string
		var milestone string
		for _, repo := range repos {
			if strings.TrimSpace(repo) == "" {
				continue
			}
			cmd := fmt.Sprintf("gh issue list -R %s --label dispatched --state open --limit 10 --json number,title,milestone", shellQuote(repo))
			res, err := runRemoteRolloutCommand(ctx, client, host, "list-dispatched-issues", cmd)
			if err != nil {
				continue
			}
			issues, ms := parseDispatchedIssuesJSON(repo, res.Stdout)
			all = append(all, issues...)
			if milestone == "" && ms != "" {
				milestone = ms
			}
		}
		return all, milestone, nil
	}
	if strings.TrimSpace(workspace) == "" {
		return nil, "", nil
	}
	cmd := fmt.Sprintf("cd %s && gh issue list --label dispatched --state open --limit 10 --json number,title,milestone", shellQuote(workspace))
	res, err := runRemoteRolloutCommand(ctx, client, host, "list-dispatched-issues", cmd)
	if err != nil {
		return nil, "", err
	}
	issues, ms := parseDispatchedIssuesJSON("", res.Stdout)
	return issues, ms, nil
}

func parseDispatchedIssuesJSON(repo string, raw []byte) ([]string, string) {
	var parsed []ghDispatchedIssue
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, ""
	}
	var out []string
	var milestone string
	for _, iss := range parsed {
		prefix := fmt.Sprintf("#%d", iss.Number)
		if repo != "" {
			prefix = fmt.Sprintf("%s#%d", repo, iss.Number)
		}
		line := fmt.Sprintf("%s: %s", prefix, singleLineText(iss.Title, 140))
		if iss.Milestone != nil && strings.TrimSpace(iss.Milestone.Title) != "" {
			ms := strings.TrimSpace(iss.Milestone.Title)
			if milestone == "" {
				milestone = ms
			}
			line += fmt.Sprintf(" [%s]", ms)
		}
		out = append(out, line)
	}
	return out, milestone
}

func cleanNonEmptyLines(in []string) []string {
	var out []string
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func singleLineText(s string, maxBytes int) string {
	joined := strings.Join(strings.Fields(s), " ")
	if maxBytes <= 0 || len(joined) <= maxBytes {
		return joined
	}
	clipped, _ := truncateUTF8Bytes(joined, maxBytes)
	return clipped
}

func truncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}
	if maxBytes <= len(rolloutTruncateMarker) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut], true
	}
	cut := maxBytes - len(rolloutTruncateMarker)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\r\n") + rolloutTruncateMarker, true
}
