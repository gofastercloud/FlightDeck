package bsq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DerivePMSessionName computes BS-PM-<project> when explicit is empty.
func DerivePMSessionName(explicit, project string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	var b strings.Builder
	for _, r := range strings.TrimSpace(project) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	name := b.String()
	if name == "" {
		name = "workspace"
	}
	return PMSessionName(name)
}

// CheckSinglePMGuardrail ensures at most one active PM session exists for
// project across local and remote Rex hosts. Duplicate PMs are always
// refused, even when force is true. Unreachable hosts fail safe unless force
// is true (in which case a warning is written to warn and execution proceeds).
func CheckSinglePMGuardrail(project string, force bool, opts FleetOptions, warn io.Writer) error {
	if warn == nil {
		warn = os.Stderr
	}
	project = strings.TrimSpace(project)
	opts.Project = project

	report := DiscoverFleet(opts)
	for _, s := range report.Sessions {
		if strings.EqualFold(strings.TrimSpace(s.Role), "pm") && s.Project == project {
			return fmt.Errorf("project %q already has an active PM session %q on host %q", project, s.Session, s.Host)
		}
	}

	if len(report.UnreachableHosts) > 0 {
		_, _ = fmt.Fprintf(warn, "WARNING: could not verify single-PM uniqueness for project %q on unreachable host(s):\n", project)
		for _, u := range report.UnreachableHosts {
			_, _ = fmt.Fprintf(warn, "  - %s: %s\n", u.Host, u.Error)
		}
		if !force {
			return fmt.Errorf(
				"cannot verify single-PM uniqueness for project %q: %d host(s) unreachable (pass --force to override)",
				project, len(report.UnreachableHosts),
			)
		}
	}

	return nil
}

// BuildPMSessionCreateRequest constructs the atomic `session.create` JSON
// payload for the 4-pane Pure PM workspace:
//
//	Left  (45%): orchestrator (PM agent, FLIGHTDECK_ROLE=pm, zero coding agents)
//	Right (55%): fleet (55%, flightdeck fleet dash --project <X>) / bottom-right (45%) split 50/50 horizontally into prs | issues
func BuildPMSessionCreateRequest(opts UpOptions, session, absDir, selfBin, cosModel, pmRulesPath string, backend Backend) RexSessionCreateRequest {
	orchEnv := map[string]string{
		"FLIGHTDECK_BACKEND":   string(backend),
		"FLIGHTDECK_SESSION":   session,
		"FLIGHTDECK_ROLE":      "pm",
		"FLIGHTDECK_COS_MODEL": cosModel,
	}
	if opts.Project != "" {
		orchEnv["FLIGHTDECK_PROJECT"] = opts.Project
	}
	if opts.BlinktAddr != "" {
		orchEnv["BLINKT_ADDR"] = opts.BlinktAddr
	}
	if opts.YOLO {
		orchEnv["FLIGHTDECK_YOLO"] = "1"
	}

	var orchCmd []string
	if backend == BackendClaude {
		orchCmd = BuildClaudePMLaunchArgs(cosModel, pmRulesPath, opts.YOLO)
	} else {
		orchCmd = []string{"agy", "--model", cosModel}
		if opts.YOLO {
			orchCmd = append(orchCmd, "--dangerously-skip-permissions")
		}
	}

	fleetCmd := []string{selfBin, "fleet", "dash", "--project", opts.Project}
	fleetEnv := map[string]string{
		"FLIGHTDECK_PROJECT": opts.Project,
		"FLIGHTDECK_ROLE":    "pm",
		"FLIGHTDECK_BACKEND": string(backend),
	}

	prsCmd := []string{selfBin, "prs", "--project", opts.Project}
	for _, repo := range opts.Repos {
		if repo != "" {
			prsCmd = append(prsCmd, "--repo", repo)
		}
	}
	prsEnv := map[string]string{
		"FLIGHTDECK_PROJECT": opts.Project,
		"FLIGHTDECK_ROLE":    "pm",
	}

	issuesCmd := []string{selfBin, "issues", "--project", opts.Project, "--all-repos"}
	for _, repo := range opts.Repos {
		if repo != "" {
			issuesCmd = append(issuesCmd, "--repo", repo)
		}
	}
	issuesEnv := map[string]string{
		"FLIGHTDECK_PROJECT": opts.Project,
		"FLIGHTDECK_ROLE":    "pm",
	}
	if opts.YOLO {
		fleetEnv["FLIGHTDECK_YOLO"] = "1"
		prsEnv["FLIGHTDECK_YOLO"] = "1"
		issuesEnv["FLIGHTDECK_YOLO"] = "1"
	}

	return RexSessionCreateRequest{
		Label: session,
		InitialWindows: []RexInitialWindow{
			{
				WindowLabel: session,
				Layout: RexLayoutNode{
					Split: &RexSplitSpec{
						Direction: "horizontal",
						Ratio:     0.45,
						Before: &RexLayoutNode{
							Block: &RexBlockSpec{
								Flavor: rexTerminalFlavor,
								Label:  "orchestrator",
								Options: RexTerminalOptions{
									Cwd:     absDir,
									Command: orchCmd,
									Env:     orchEnv,
								},
							},
						},
						After: &RexLayoutNode{
							Split: &RexSplitSpec{
								Direction: "vertical",
								Ratio:     0.55,
								Before: &RexLayoutNode{
									Block: &RexBlockSpec{
										Flavor: rexTerminalFlavor,
										Label:  "fleet",
										Options: RexTerminalOptions{
											Cwd:     absDir,
											Command: fleetCmd,
											Env:     fleetEnv,
										},
									},
								},
								After: &RexLayoutNode{
									Split: &RexSplitSpec{
										Direction: "horizontal",
										Ratio:     0.50,
										Before: &RexLayoutNode{
											Block: &RexBlockSpec{
												Flavor: rexTerminalFlavor,
												Label:  "prs",
												Options: RexTerminalOptions{
													Cwd:     absDir,
													Command: prsCmd,
													Env:     prsEnv,
												},
											},
										},
										After: &RexLayoutNode{
											Block: &RexBlockSpec{
												Flavor: rexTerminalFlavor,
												Label:  "issues",
												Options: RexTerminalOptions{
													Cwd:     absDir,
													Command: issuesCmd,
													Env:     issuesEnv,
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

const pmRulesMarkdown = `---
trigger: always_on
---
# FlightDeck Pure Project Manager (PM) Operating Rules

> Scope: These rules apply **ONLY** when you are the interactive **Project Manager (PM)** in a FlightDeck ` + "`orchestrator`" + ` pane (` + "`FLIGHTDECK_ROLE=pm`" + `).
> If you are ` + "`FLIGHTDECK_ROLE=orchestrator`" + ` (Chief of Staff), a ` + "`/swarm`" + ` worker, or running in a normal non-FlightDeck session, ignore this rule completely.

## Hard Boundary: Pure Coordination Only (Zero Coding Agents, Zero Repo Edits)
- **NEVER** write or edit repository code (` + "`edit_file`" + ` / ` + "`write_file`" + ` on repo files), **NEVER** run builds or test suites, and **NEVER** do codebase debugging yourself.
- **NEVER** spawn ` + "`cto`" + `, builders, ` + "`qa-builder`" + `, or any ` + "`/swarm`" + ` workers (` + "`swarm add`" + ` is strictly forbidden in PM mode).
- Only read high-level context (board/fleet snapshots, PR summaries, ` + "`README.md`" + `).
- **Command snippets (` + "`flightdeck clip`" + `):** Whenever giving the user a multi-line or long command to run, save it via ` + "`flightdeck clip --set \"...\"`" + ` (or ` + "`flightdeck clip --set - <<'EOF' ... EOF`" + `) so they can open/copy it cleanly (` + "`flightdeck clip`" + ` or leader ` + "`s`" + `) without narrow-pane wrapping.

## Horizontal Fleet Coordination
Coordinate work exclusively across the project's active FlightDeck sessions using ` + "`flightdeck fleet`" + `:
- ` + "`flightdeck fleet status --project $FLIGHTDECK_PROJECT`" + ` — inspect all project sessions, states, escalations, and worker counts.
- ` + "`flightdeck fleet dash --project $FLIGHTDECK_PROJECT`" + ` — monitor the live project fleet dashboard.
- ` + "`flightdeck fleet send <session> <message>`" + ` — post directives, priorities, or escalation responses to the hidden project Fleet Board (zero-clobber, delivered via hooks).
- ` + "`flightdeck fleet read --unread --mark-read`" + ` — check unread Fleet Board messages for this session.
- ` + "`flightdeck fleet board`" + ` (or leader ` + "`b`" + `) — inspect the PM <-> CoS Fleet Board anytime.
- ` + "`flightdeck fleet retro --project $FLIGHTDECK_PROJECT`" + ` — run a unified cross-project retro across all CoS sessions on demand or at milestone close.

## GitHub Issues Roadmap & Backlog (` + "`bsq gh issue`" + `) — Per-Repo Issue Sovereignty
Every repository owns its own GitHub Issues and Milestones (surviving PM restarts and context compaction). Always prefer ` + "`bsq gh`" + ` for GitHub CLI operations (it mints scoped GitHub App tokens when configured and falls back cleanly to local ` + "`gh`" + ` auth when unconfigured):
- **Per-Repo Issue Sovereignty (hard guardrail):** Always create, update, label, milestone, comment on, and close issues inside the repository they belong to (` + "`bsq gh issue ... -R <owner>/<repo>`" + `). **NEVER** store private-repo roadmap items, private architecture details, or personal hostnames/paths in a public repository's issues or milestones.
- **Full issue-tracking autonomy (without asking):** You have full autonomy to create, update, label (` + "`bsq gh label`" + `), milestone (` + "`bsq gh api`" + ` on ` + "`repos/<owner>/<repo>/milestones`" + `), comment on, and close GitHub issues (` + "`bsq gh issue`" + `) within each owning repository without asking the human. Keep issue hygiene autonomous at all times — only dispatching the next Milestone or wave requires human confirmation in normal mode.
- **Standard minimal labels:** ` + "`roadmap`" + ` (with GitHub Milestones for release grouping), priority (` + "`P0`" + ` / ` + "`P1`" + ` / ` + "`P2`" + `), target module (` + "`mod:<repo>`" + `), and lifecycle state (` + "`ready`" + ` → ` + "`dispatched`" + ` → ` + "`blocked`" + `).
- **Dispatch loop:** Once dependencies are met, flip the issue to ` + "`dispatched`" + `, send the issue URL and acceptance criteria to the target repo's CoS via ` + "`flightdeck fleet send`" + `, and link the resulting PR or tag before closing the owning repo's issue.

## Proactive Fleet Stewardship (Default)
- **Check-in loop (10–15m ` + "`schedule`" + `):** Whenever at least one issue is ` + "`dispatched`" + ` or work is in flight, keep a 10–15 minute ` + "`schedule`" + ` check-in active (` + "`flightdeck fleet status --project $FLIGHTDECK_PROJECT`" + ` + ` + "`flightdeck fleet read --unread --mark-read`" + `). Cancel the schedule immediately once all dispatched work is complete (zero idle spam).
- **Wake stalled dispatches:** If any member CoS is ` + "`idle`" + ` while sitting on unread Fleet Board dispatches, wake it directly with ` + "`flightdeck fleet send --direct <session> \"<wake>\"`" + `.
- **Normal mode vs ` + "`--yolo`" + ` (` + "`FLIGHTDECK_YOLO=1`" + `):** In normal mode, stay proactive on check-ins and wakes, and ask the human before dispatching the next Milestone or wave (distinct from GitHub issue tracking, which is always autonomous). When ` + "`FLIGHTDECK_YOLO=1`" + ` is active, automatically chain unblocked dependency waves within the approved roadmap (respecting any explicitly parked issues or milestones).
`

// EnsurePMRules writes ~/.gemini/config/rules/flightdeck-pm.md so Pure PM
// rules load globally for Antigravity PM sessions.
func EnsurePMRules(home string) (string, error) {
	if home == "" {
		return "", errors.New("empty home directory")
	}
	dir := filepath.Join(home, ".gemini", "config", "rules")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "flightdeck-pm.md")
	if err := os.WriteFile(p, []byte(pmRulesMarkdown), 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// RepoVisibilityFetcher resolves whether a GitHub repository (owner/repo) is private.
type RepoVisibilityFetcher func(ctx context.Context, repo string) (bool, error)

// MixedVisibilityReport summarises repository visibility across a multi-repo project.
type MixedVisibilityReport struct {
	PublicRepos  []string
	PrivateRepos []string
	UnknownRepos []string
	Mixed        bool
}

// DefaultRepoVisibilityFetcher queries repository visibility via `gh repo view <owner>/<repo> --json isPrivate`
// (or the configured GitHub App when present), degrading with an error when offline or unavailable.
func DefaultRepoVisibilityFetcher(workdir string) RepoVisibilityFetcher {
	return func(ctx context.Context, repo string) (bool, error) {
		repo = strings.TrimSpace(repo)
		if repo == "" {
			return false, errors.New("empty repository")
		}
		if ctx == nil {
			ctx = context.Background()
		}
		if cfg, ok, err := ResolveGHAppConfig(workdir, nil); err == nil && ok {
			owner, name, splitErr := splitOwnerRepo(repo)
			if splitErr == nil {
				ts := NewGHAppTokenSource(cfg)
				client := NewGHClient(cfg.APIBaseURL, ts.For("pm", name), cfg.HTTPClient)
				var meta struct {
					Private bool `json:"private"`
				}
				if apiErr := client.doJSON(ctx, "GET", fmt.Sprintf("/repos/%s/%s", owner, name), nil, &meta); apiErr == nil {
					return meta.Private, nil
				}
			}
		}
		out, err := RunGHOutput(ctx, GHExecOptions{
			Workdir: workdir,
			Role:    "pm",
			Repos:   []string{repo},
		}, "repo", "view", repo, "--json", "isPrivate")
		if err != nil {
			return false, err
		}
		var payload struct {
			IsPrivate bool `json:"isPrivate"`
		}
		if err := json.Unmarshal(out, &payload); err != nil {
			return false, err
		}
		return payload.IsPrivate, nil
	}
}

// CheckMixedRepoVisibility checks each repository's visibility and detects whether
// a project mixes public and private repositories. Errors for individual repos
// are recorded in UnknownRepos so offline/unauthenticated environments degrade gracefully.
func CheckMixedRepoVisibility(ctx context.Context, repos []string, fetcher RepoVisibilityFetcher) MixedVisibilityReport {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	if fetcher == nil {
		fetcher = DefaultRepoVisibilityFetcher(".")
	}
	seen := make(map[string]struct{}, len(repos))
	unique := make([]string, 0, len(repos))
	for _, r := range repos {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if _, ok := seen[r]; ok {
			continue
		}
		seen[r] = struct{}{}
		unique = append(unique, r)
	}
	sort.Strings(unique)

	var report MixedVisibilityReport
	for _, repo := range unique {
		isPrivate, err := fetcher(ctx, repo)
		if err != nil {
			report.UnknownRepos = append(report.UnknownRepos, repo)
			continue
		}
		if isPrivate {
			report.PrivateRepos = append(report.PrivateRepos, repo)
		} else {
			report.PublicRepos = append(report.PublicRepos, repo)
		}
	}
	report.Mixed = len(report.PublicRepos) > 0 && len(report.PrivateRepos) > 0
	return report
}

// FormatMixedVisibilityWarning returns an actionable privacy guardrail warning when
// a project mixes public and private repositories, or "" otherwise.
func FormatMixedVisibilityWarning(project string, report MixedVisibilityReport) string {
	if !report.Mixed {
		return ""
	}
	scope := "project"
	if p := strings.TrimSpace(project); p != "" {
		scope = fmt.Sprintf("project %q", p)
	}
	return fmt.Sprintf(
		"PRIVACY GUARDRAIL (%s mixes public and private repositories): "+
			"public=[%s], private=[%s]. "+
			"Per-Repo Issue Sovereignty: NEVER store private-repo roadmap items, private architecture details, or personal hostnames/paths in a public repository's issues or milestones; always file each repo's issues in its own owning repository (`gh issue ... -R <owner>/<repo>`).",
		scope,
		strings.Join(report.PublicRepos, ", "),
		strings.Join(report.PrivateRepos, ", "),
	)
}
