package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"io"
	"os"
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
	return bsq.PMSessionName(name)
}

// CheckSinglePMGuardrail ensures at most one active PM session exists for
// project across local and remote Rex hosts. Duplicate PMs are always
// refused, even when force is true. Unreachable hosts fail safe unless force
// is true (in which case a warning is written to warn and execution proceeds).
func CheckSinglePMGuardrail(project string, force bool, opts fleet.FleetOptions, warn io.Writer) error {
	if warn == nil {
		warn = os.Stderr
	}
	project = strings.TrimSpace(project)
	opts.Project = project

	report := fleet.DiscoverFleet(opts)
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
//	Left  (45%): orchestrator (PM agent, BSQ_ROLE=pm, zero coding agents)
//	Right (55%): fleet (55%, bsq fleet dash --project <X>) / bottom-right (45%) split 50/50 horizontally into prs | issues
func BuildPMSessionCreateRequest(opts UpOptions, session, absDir, selfBin, cosModel, pmRulesPath string, backend bsq.Backend) RexSessionCreateRequest {
	orchEnv := map[string]string{
		"BSQ_BACKEND":   string(backend),
		"BSQ_SESSION":   session,
		"BSQ_ROLE":      "pm",
		"BSQ_COS_MODEL": cosModel,
	}
	setNonEmpty(orchEnv, "BSQ_PROJECT", opts.Project)
	setNonEmpty(orchEnv, "BLINKT_ADDR", opts.BlinktAddr)
	if opts.YOLO {
		orchEnv["BSQ_YOLO"] = "1"
	}

	orchCmd := buildOrchestratorCmd(backend, true, cosModel, pmRulesPath, opts.YOLO)
	fleetCmd := []string{selfBin, "fleet", "dash", "--project", opts.Project}
	prsCmd := appendRepoFlags([]string{selfBin, "prs", "--project", opts.Project}, opts.Repos)
	issuesCmd := appendRepoFlags([]string{selfBin, "issues", "--project", opts.Project, "--all-repos"}, opts.Repos)

	paneEnv := func(extra ...string) map[string]string {
		m := map[string]string{"BSQ_PROJECT": opts.Project, "BSQ_ROLE": "pm"}
		if opts.YOLO {
			m["BSQ_YOLO"] = "1"
		}
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}

	layoutSpec := resolveLayoutSpec(opts.Layout, absDir, opts.HomeDir, opts.Getenv, DefaultPMLayout(), func(c ResolvedLayoutConfig) LayoutNode { return c.PM })
	blocks := map[string]bsq.RexBlockSpec{
		"orchestrator": terminalBlock("orchestrator", absDir, orchCmd, orchEnv),
		"fleet":        terminalBlock("fleet", absDir, fleetCmd, paneEnv("BSQ_BACKEND", string(backend))),
		"prs":          terminalBlock("prs", absDir, prsCmd, paneEnv()),
		"issues":       terminalBlock("issues", absDir, issuesCmd, paneEnv()),
	}
	return buildRexSessionCreateRequest(session, layoutSpec, DefaultPMLayout(), blocks)
}

const pmRulesMarkdown = `---
trigger: always_on
---
# BorderSquirrel Pure Project Manager (PM) Operating Rules

> Scope: These rules apply **ONLY** when you are the interactive **Project Manager (PM)** in a BorderSquirrel ` + "`orchestrator`" + ` pane (` + "`BSQ_ROLE=pm`" + `).
> If you are ` + "`BSQ_ROLE=orchestrator`" + ` (Chief of Staff), a ` + "`/swarm`" + ` worker, or running in a normal non-BorderSquirrel session, ignore this rule completely.

## Hard Boundary: Pure Coordination Only (Zero Coding Agents, Zero Repo Edits)
- **NEVER** write or edit repository code (` + "`edit_file`" + ` / ` + "`write_file`" + ` on repo files), **NEVER** run builds or test suites, and **NEVER** do codebase debugging yourself.
- **NEVER** spawn ` + "`cto`" + `, builders, ` + "`qa-builder`" + `, or any ` + "`/swarm`" + ` workers (` + "`swarm add`" + ` is strictly forbidden in PM mode).
- Only read high-level context (board/fleet snapshots, PR summaries, ` + "`README.md`" + `).
- **Command snippets (` + "`bsq clip`" + `):** Whenever giving the user a multi-line or long command to run, save it via ` + "`bsq clip --set \"...\"`" + ` (or ` + "`bsq clip --set - <<'EOF' ... EOF`" + `) so they can open/copy it cleanly (` + "`bsq clip`" + ` or leader ` + "`s`" + `) without narrow-pane wrapping.

## Horizontal Fleet Coordination
Coordinate work exclusively across the project's active BorderSquirrel sessions using ` + "`bsq fleet`" + `:
- ` + "`bsq fleet status --project $BSQ_PROJECT`" + ` — inspect all project sessions, states, escalations, and worker counts.
- ` + "`bsq fleet dash --project $BSQ_PROJECT`" + ` — monitor the live project fleet dashboard.
- ` + "`bsq fleet send <session> <message>`" + ` — post directives, priorities, or escalation responses to the hidden project Fleet Board (zero-clobber, delivered via hooks).
- ` + "`bsq fleet read --unread --mark-read`" + ` — check unread Fleet Board messages for this session.
- ` + "`bsq fleet board`" + ` (or leader ` + "`b`" + `) — inspect the PM <-> CoS Fleet Board anytime.
- ` + "`bsq fleet retro --project $BSQ_PROJECT`" + ` — run a unified cross-project retro across all CoS sessions on demand or at milestone close.

## GitHub Issues Roadmap & Backlog (` + "`bsq gh issue`" + `) — Per-Repo Issue Sovereignty
Every repository owns its own GitHub Issues and Milestones (surviving PM restarts and context compaction). Always prefer ` + "`bsq gh`" + ` for GitHub CLI operations (it mints scoped GitHub App tokens when configured and falls back cleanly to local ` + "`gh`" + ` auth when unconfigured):
- **Per-Repo Issue Sovereignty (hard guardrail):** Always create, update, label, milestone, comment on, and close issues inside the repository they belong to (` + "`bsq gh issue ... -R <owner>/<repo>`" + `). **NEVER** store private-repo roadmap items, private architecture details, or personal hostnames/paths in a public repository's issues or milestones.
- **Full issue-tracking autonomy (without asking):** You have full autonomy to create, update, label (` + "`bsq gh label`" + `), milestone (` + "`bsq gh api`" + ` on ` + "`repos/<owner>/<repo>/milestones`" + `), comment on, and close GitHub issues (` + "`bsq gh issue`" + `) within each owning repository without asking the human. Keep issue hygiene autonomous at all times — only dispatching the next Milestone or wave requires human confirmation in normal mode.
- **Standard minimal labels:** ` + "`roadmap`" + ` (with GitHub Milestones for release grouping), priority (` + "`P0`" + ` / ` + "`P1`" + ` / ` + "`P2`" + `), target module (` + "`mod:<repo>`" + `), and lifecycle state (` + "`ready`" + ` → ` + "`dispatched`" + ` → ` + "`blocked`" + `).
- **Dispatch loop:** Once dependencies are met, flip the issue to ` + "`dispatched`" + `, send the issue URL and acceptance criteria to the target repo's CoS via ` + "`bsq fleet send`" + `, and link the resulting PR or tag before closing the owning repo's issue.

## Proactive Fleet Stewardship (Default)
- **Event-driven auto-wake + mechanical safety net (zero-LLM polling):** High-signal Fleet Board posts (` + "`[done]`" + `, ` + "`[escalate]`" + `, ` + "`[approval]`" + `, ` + "`[blocked]`" + `, ` + "`[dispatch]`" + `) automatically wake ` + "`idle`" + `/` + "`waiting`" + ` sessions (zero-clobber on active turns, burst-debounced, no wake on routine ` + "`[status]`" + ` — zero idle spam). ` + "`bsq fleet dash`" + ` and ` + "`bsq watch`" + ` also run a deterministic Go safety-net sweep for unread high-signal messages. **Do NOT create prompt-based 10–15m ` + "`schedule`" + ` polling loops.**
- **Manual emergency override:** If a member CoS is stuck or needs an immediate out-of-band nudge, wake it directly with ` + "`bsq fleet send --direct <session> \"<wake>\"`" + ` (or ` + "`--wake`" + ` to force a board-backed wake).
- **Normal mode vs ` + "`--yolo`" + ` (` + "`BSQ_YOLO=1`" + `):** In normal mode, ask the human before dispatching the next Milestone or wave (distinct from GitHub issue tracking, which is always autonomous). When ` + "`BSQ_YOLO=1`" + ` is active, automatically chain unblocked dependency waves within the approved roadmap (respecting any explicitly parked issues or milestones).
`

// EnsurePMRules writes ~/.gemini/config/rules/bsq-pm.md so Pure PM
// rules load globally for Antigravity PM sessions.
func EnsurePMRules(home string) (string, error) {
	return ensureGeminiRuleFile(home, "bsq-pm.md", pmRulesMarkdown)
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
		if cfg, ok, err := gh.ResolveGHAppConfig(workdir, nil); err == nil && ok {
			owner, name, splitErr := bsq.SplitOwnerRepo(repo)
			if splitErr == nil {
				ts := gh.NewGHAppTokenSource(cfg)
				client := gh.NewGHClient(cfg.APIBaseURL, ts.For("pm", name), cfg.HTTPClient)
				var meta struct {
					Private bool `json:"private"`
				}
				if apiErr := client.DoJSON(ctx, "GET", fmt.Sprintf("/repos/%s/%s", owner, name), nil, &meta); apiErr == nil {
					return meta.Private, nil
				}
			}
		}
		out, err := gh.RunGHOutput(ctx, gh.GHExecOptions{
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
	unique := bsq.DeduplicateRepoList(repos)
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
