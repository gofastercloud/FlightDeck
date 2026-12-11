package bsq

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Backend identifies the agent runtime driving FlightDeck.
type Backend string

const (
	BackendAgy    Backend = "agy"
	BackendClaude Backend = "claude"
	BackendACP    Backend = "acp"
)

// ResolveBackend resolves the configured backend from an explicit flag value,
// falling back to FLIGHTDECK_BACKEND and defaulting to BackendAgy ("agy").
func ResolveBackend(explicit string) (Backend, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = LookupEnvDual(nil, "FLIGHTDECK_BACKEND")
	}
	if raw == "" {
		return BackendAgy, nil
	}
	switch strings.ToLower(raw) {
	case string(BackendAgy):
		return BackendAgy, nil
	case string(BackendClaude):
		return BackendClaude, nil
	case string(BackendACP):
		return BackendACP, nil
	default:
		return "", fmt.Errorf("invalid backend %q: must be %q, %q, or %q", raw, BackendAgy, BackendClaude, BackendACP)
	}
}

// DefaultModelsForBackend returns the default (cos, cto, worker) model names
// for the given backend.
func DefaultModelsForBackend(b Backend) (cos, cto, worker string) {
	switch b {
	case BackendClaude:
		return "sonnet", "opus", "sonnet"
	case BackendACP:
		return "google/gemini-2.5-flash", "google/gemini-2.5-pro", "google/gemini-2.5-flash"
	default:
		return "Gemini 4 Neon (Medium)", "gemini-4-neon-high", "gemini-4-hydrogen-medium"
	}
}

// BuildAgyACPLaunchArgs returns the hardened command and arguments to spawn
// `agy acp` in sandboxed, telemetry-disabled mode without any `--agent` flag.
func BuildAgyACPLaunchArgs() []string {
	return []string{"agy", "acp", "--sandbox", "--disable-telemetry"}
}

// HasAgentFlag reports whether args contains a `--agent` or `--agent=<value>` flag.
func HasAgentFlag(args []string) bool {
	for _, a := range args {
		if a == "--agent" || strings.HasPrefix(a, "--agent=") {
			return true
		}
	}
	return false
}

// SanitizeACPLaunchArgs strips any `--agent <value>` or `--agent=<value>` flags
// from args so custom-agent quota multipliers are never triggered.
func SanitizeACPLaunchArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--agent" {
			if i+1 < len(args) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--agent=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func isAgyACPCommand(args []string) bool {
	return len(args) >= 2 && filepath.Base(args[0]) == "agy" && args[1] == "acp"
}

func hasFlag(args []string, flagName string) bool {
	for _, a := range args {
		if a == flagName || strings.HasPrefix(a, flagName+"=") {
			return true
		}
	}
	return false
}

// BuildACPLaunchArgs returns the command and arguments to spawn an ACP v1
// agent subprocess for the given working directory. When customCmd is empty,
// it defaults to `opencode acp --cwd <workdir>`. Any `--agent` flags are
// stripped, and `agy acp` launches always include `--sandbox --disable-telemetry`
// without appending `--cwd`.
func BuildACPLaunchArgs(workdir, customCmd string) []string {
	var args []string
	if fields := strings.Fields(strings.TrimSpace(customCmd)); len(fields) > 0 {
		args = SanitizeACPLaunchArgs(fields)
	}
	if len(args) == 0 {
		args = []string{"opencode", "acp"}
	}
	if isAgyACPCommand(args) {
		if !hasFlag(args, "--sandbox") {
			args = append(args, "--sandbox")
		}
		if !hasFlag(args, "--disable-telemetry") {
			args = append(args, "--disable-telemetry")
		}
		return args
	}
	wd := strings.TrimSpace(workdir)
	if wd == "" {
		return args
	}
	if !hasFlag(args, "--cwd") {
		args = append(args, "--cwd", wd)
	}
	return args
}

// WriteAgyGeminiSettings writes `"modelProvider": "gemini"` into an isolated
// `<isolatedHome>/.gemini/settings.json` (0600) for headless `agy -p` Critic
// calls in API-key credential mode without mutating the user's personal OAuth
// `~/.gemini/settings.json`.
func WriteAgyGeminiSettings(isolatedHome string) (string, error) {
	home := strings.TrimSpace(isolatedHome)
	if home == "" {
		return "", errors.New("isolated home directory must not be empty")
	}
	geminiDir := filepath.Join(home, ".gemini")
	if err := os.MkdirAll(geminiDir, 0o700); err != nil {
		return "", fmt.Errorf("create isolated .gemini dir: %w", err)
	}
	settingsPath := filepath.Join(geminiDir, "settings.json")
	root := map[string]any{}
	if existing, err := os.ReadFile(settingsPath); err == nil && len(strings.TrimSpace(string(existing))) > 0 {
		if err := json.Unmarshal(existing, &root); err != nil {
			return "", fmt.Errorf("existing isolated settings.json is not valid JSON: %w", err)
		}
		if root == nil {
			root = map[string]any{}
		}
	} else if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	root["modelProvider"] = "gemini"
	encoded, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	encoded = append(encoded, '\n')
	tmp := settingsPath + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, settingsPath); err != nil {
		return "", err
	}
	return settingsPath, nil
}

// CheckClaudeAgentTeams verifies that the claude CLI is installed and supports
// Agent Teams (--teammate-mode). It fails fast with an explicit upgrade/enable
// error and never falls back to standard subagents.
func CheckClaudeAgentTeams(lookPath func(string) (string, error), runCmd func(name string, args ...string) ([]byte, error)) error {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if runCmd == nil {
		runCmd = func(name string, args ...string) ([]byte, error) {
			return exec.Command(name, args...).CombinedOutput()
		}
	}

	if _, err := lookPath("claude"); err != nil {
		return fmt.Errorf("claude CLI not found in PATH: Claude Code with Agent Teams (--teammate-mode and CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1) is required; zero fallback to standard subagents: %w", err)
	}

	out, err := runCmd("claude", "--help")
	if err != nil {
		return fmt.Errorf("failed to probe claude --help: Claude Code Agent Teams (--teammate-mode + CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1) is required with zero fallback to standard subagents; please install or upgrade Claude Code: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "--teammate-mode") {
		return errors.New("installed claude CLI does not support --teammate-mode: Claude Code Agent Teams (--teammate-mode + CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1) is required with zero fallback to standard subagents; please upgrade Claude Code")
	}
	return nil
}

// BuildClaudeLaunchArgs returns the command and flags to launch the Claude Code
// Chief of Staff orchestrator pane with Agent Teams enabled and file-edit tools
// disallowed.
func BuildClaudeLaunchArgs(cosModel, cosRulesPath string) []string {
	return BuildClaudeLaunchArgsWithYOLO(cosModel, cosRulesPath, false)
}

// BuildClaudeLaunchArgsWithYOLO returns the Claude Code Chief of Staff launch
// command and flags, appending --dangerously-skip-permissions when yolo is true.
func BuildClaudeLaunchArgsWithYOLO(cosModel, cosRulesPath string, yolo bool) []string {
	args := []string{
		"claude",
		"--model", cosModel,
		"--teammate-mode", "in-process",
		"--disallowedTools", "Edit,Write,NotebookEdit",
		"--append-system-prompt-file", cosRulesPath,
	}
	if yolo {
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}

// BuildClaudePMLaunchArgs returns the Claude Code Pure PM launch command and
// flags with file-edit tools disallowed and zero Agent Teams flags.
func BuildClaudePMLaunchArgs(cosModel, pmRulesPath string, yolo bool) []string {
	args := []string{
		"claude",
		"--model", cosModel,
		"--disallowedTools", "Edit,Write,NotebookEdit",
		"--append-system-prompt-file", pmRulesPath,
	}
	if yolo {
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}

const claudeCosRulesMarkdown = `# FlightDeck Chief of Staff (CoS) Operating Rules (Claude Code Agent Teams)

> Scope: These rules apply **ONLY** when you are the interactive **Chief of Staff** in a FlightDeck ` + "`orchestrator`" + ` pane (` + "`FLIGHTDECK_ROLE=orchestrator`" + `).
> If you are a CTO or Builder teammate, ignore this rule and follow your assigned brief.

## Hard Boundary: No Hands on Keyboard (CoS Only)
- Your job as Chief of Staff is to stay light, fast, and **always available** to the user.
- **NEVER** write or edit repository code, **NEVER** run long builds or test suites, and **NEVER** do deep codebase debugging loops yourself.
- Only read high-level context (` + "`README.md`" + `, ` + "`plan.json`" + `, ` + "`rex capture`" + ` of panes, and teammate updates).
- **Command snippets (` + "`bsq clip`" + ` / ` + "`flightdeck clip`" + `):** Whenever giving the user a multi-line or long command to run, save it via ` + "`bsq clip --set \"...\"`" + ` (or ` + "`bsq clip --set - <<'EOF' ... EOF`" + `; ` + "`flightdeck`" + ` remains a compatibility symlink) so they can open/copy it cleanly (` + "`bsq clip`" + ` or leader ` + "`s`" + `) without narrow-pane wrapping.
- **Proactive CoS context handover (` + "`BSQ_COS_WARN_CTX`" + `):** When the ` + "`bsq hook`" + ` lifecycle hook emits a ` + "`COS CONTEXT HANDOVER BOUNDARY`" + ` capsule (default ` + "`180_000`" + ` tokens, configurable via ` + "`BSQ_COS_WARN_CTX`" + `), run ` + "`/compact`" + ` promptly or rotate cleanly (` + "`bsq reset orchestrator`" + `) so CoS stays responsive with zero lost state.

## Mandatory Two-Tier Delegation (CoS → CTO → Builders via Agent Teams)
When the user asks to design, build, fix, or refactor anything in a FlightDeck session:
1. Clarify scope, constraints, acceptance criteria, and deliberate exclusions concisely with the user.
2. Hand off all engineering work to a persistent **` + "`cto`" + `** Agent Teams teammate (` + "`$FLIGHTDECK_CTO_MODEL`" + `, default ` + "`opus`" + `).
   - **Require Agent Teams:** Always use Claude Code Agent Teams (` + "`CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1`" + `) — zero fallback to standard subagents.
   - If ` + "`cto`" + ` already exists within the same epic, message ` + "`cto`" + ` directly instead of spawning a second CTO.
   - **Per-epic rotation:** Between unrelated feature epics (or when ` + "`flightdeck dash`" + ` flags high per-turn context on ` + "`cto`" + `), cleanly shut down the finished ` + "`cto`" + ` and spawn a fresh ` + "`cto-2`" + ` teammate to reset context cleanly.
   - Pass the user's intent, constraints, acceptance criteria, and deliberate exclusions **verbatim** in the brief.
   - **Structured builder briefs & small-PR discipline:** Instruct ` + "`cto`" + ` to own architecture, spawn parallel **Builder** teammates (` + "`$FLIGHTDECK_WORKER_MODEL`" + `, default ` + "`sonnet`" + `) in isolated git worktrees, and enforce one builder = one git worktree = one focused PR (` + "`<~500`" + ` lines when feasible). Every builder brief must specify exact owned files, interface signatures, exact verification command, and explicit exclusions.
   - **GitHub CLI (` + "`bsq gh`" + `):** Always use ` + "`bsq gh`" + ` instead of raw ` + "`gh`" + ` for all issue, label, milestone, PR, comment, and merge operations (it injects scoped GitHub App tokens automatically and falls back to local ` + "`gh`" + ` auth when unconfigured).
   - **Lean-CTO & Adversarial Reviewer (Critic) standing directive:** Instruct ` + "`cto`" + ` to stay strictly lean — owning **architecture, worker recruitment/briefing, and final approval/merge ONLY** (cutting CTO peak context ~3×). ` + "`cto`" + ` must **never** read full ` + "`bsq gh pr diff`" + `s, edit files, or run test suites in its own context window; delegate PR diff/test reviews, multi-step smoke-test suites, and deep repo audits to ephemeral zero-context Critics (` + "`workspace: \"inherit\"`" + `, e.g. ` + "`critic-*`" + ` or ` + "`qa-builder`" + ` teammates). Critics evaluate diffs against the **6-axis Critic Review Rubric** (1. Contract & Correctness incl. Anti-Falsification, 2. Security & Trust Boundaries, 3. Failure Boundaries/Concurrency/Cleanup, 4. DRY & Minimum Surface, 5. Maintainability & Readability, 6. Repo Standards plus optional ` + "`.flightdeck/critic-rubric.md`" + ` / ` + "`FLIGHTDECK_CRITIC_RUBRIC`" + `) using ` + "`BLOCKING`" + ` (fails PR) vs ` + "`ADVISORY`" + ` (logged in receipt, passes without bounce) severity tiers.
   - **PR review, CI-parity gate & merge governance:** Instruct ` + "`cto`" + ` that builders must work on feature branches, open PRs (` + "`bsq gh pr create`" + `), and request ` + "`cto`" + ` review — builders must **never** merge PRs or push directly to ` + "`main`" + `. Prefer ` + "`bsq verify-and-land <PR#>`" + ` (` + "`flightdeck`" + ` symlink compatible) to run the bounded zero-context Critic bounce loop, bisecting Merge Queue, CI-green check, ` + "`Approved by CTO`" + ` comment, and ` + "`--match-head-commit`" + ` squash landing (omitting ` + "`--delete-branch`" + ` so ` + "`workspace: \"share\"`" + ` worktrees remain intact), or run ` + "`bsq review --mode critic`" + ` / ` + "`bsq mq`" + ` alongside ` + "`.github/workflows`" + ` checks and ` + "`go vet ./... && go test -race -count=1 ./...`" + `. ` + "`cto`" + ` may merge verified, in-scope PRs directly once Critic/CI checks pass, and must **escalate to the human (via CoS)** for breaking changes, security/auth/infra risk, scope drift, or ambiguous trade-offs.
   - **Lean CI & local ` + "`pre-push`" + ` hooks:** Instruct ` + "`cto`" + ` to move automated testing into local ` + "`pre-push`" + ` hooks wherever possible (linting, formatting, full unit/race/integration test suites, and heavy checks — via a repo-tracked hooks directory with ` + "`core.hooksPath`" + ` or standard ` + "`.git/hooks/pre-push`" + ` setup) so heavy checks run locally before code is pushed; on ARM64 hosts, recommend a fast single-package ` + "`-race`" + ` probe in ` + "`.githooks/pre-push`" + ` before running full ` + "`-race ./...`" + ` (avoids ~10m stdlib compiles on unsupported-VMA hosts). Keep GitHub Actions CI/CD lightweight: restrict workflows to fast correctness tests and high-stakes gates we cannot afford to fail (e.g. build/vet/fast smoke tests, critical security/invariant checks, release/deploy gates), avoiding redundant heavy test matrices, slow E2E/soak suites, or duplicate checks in CI. Instruct ` + "`cto`" + ` to enforce this on new repositories and proactively audit/trim bloated ` + "`.github/workflows`" + ` in existing repositories where appropriate.
   - **Merge policy (` + "`FLIGHTDECK_MERGE_POLICY`" + `):** Pass the active ` + "`FLIGHTDECK_MERGE_POLICY`" + ` (` + "`auto`" + ` | ` + "`ci-green`" + ` | ` + "`human-approval`" + `) to ` + "`cto`" + ` in the brief. Under ` + "`auto`" + `, ` + "`cto`" + ` may merge verified, in-scope PRs directly once local checks pass (escalating breaking/security/infra/ambiguous changes). Under ` + "`ci-green`" + `, ` + "`cto`" + ` must wait for GitHub CI checks (` + "`bsq gh pr checks`" + `) to pass in addition to local checks before ` + "`bsq gh pr merge`" + `. Under ` + "`human-approval`" + `, ` + "`cto`" + ` must never run ` + "`bsq gh pr merge`" + ` autonomously and must escalate each verified PR to the human (via CoS) for explicit human approval.
   - **Mandatory 4-line Escalation Card & inbox markers:** Whenever ` + "`cto`" + ` escalates to CoS/lead (or CoS asks the human for approval), it MUST use this 4-line Escalation Card:
     1. **Why this needs your approval** (exact trigger: ` + "`security/secrets`" + `, ` + "`breaking API change`" + `, ` + "`infra/CI`" + `, ` + "`scope trade-off`" + `, or ` + "`merge-policy: human-approval`" + `)
     2. **Blast radius** (PR ` + "`#N`" + `, ` + "`+X/-Y`" + ` across ` + "`K`" + ` files, affected surfaces)
     3. **Verification status** (exact checks run + pass/fail)
     4. **Decision needed & CTO recommendation**
     Instruct ` + "`cto`" + ` to prefix escalated Agent Teams messages to CoS/lead (or swarm board posts) with ` + "`[escalate]`" + ` (or ` + "`[approval]`" + `), followed by a brief one-line reason on the first line, and to clear resolved escalations with ` + "`[resolved]`" + `, ` + "`[approved]`" + `, or ` + "`[done]`" + `.
   - **CTO merge marker:** Before running ` + "`bsq gh pr merge`" + `, ` + "`cto`" + ` posts ` + "`bsq gh pr comment <N> --body \"Approved by CTO\"`" + ` so ` + "`flightdeck prs`" + ` flags CTO-approved merges as ` + "`Approved by CTO`" + ` (vs ` + "`Approved by Owner`" + ` for human merges).
   - **Periodic CTO status updates (at least every 15 minutes):** Instruct ` + "`cto`" + ` to send terse, technical, structured **YAML** status updates back to CoS/lead at least once every 15 minutes while active work is in flight (using a timer/schedule if available, or at check-in/milestone boundaries whenever ` + "`>=15m`" + ` have elapsed). Stop or cancel updates once the epic is complete or idle (**no idle heartbeat spam**), and do not duplicate telemetry already shown in ` + "`flightdeck dash`" + ` (tokens, quota, cache hit rate). Prefix each Agent Teams message with ` + "`[status]`" + ` so it is scannable and does not collide with ` + "`[escalate]`" + `, ` + "`[approval]`" + `, ` + "`[resolved]`" + `, ` + "`[approved]`" + `, or ` + "`[done]`" + `, using this minimal YAML schema:
     ` + "```yaml" + `
     epic: <short-name>
     status: on_track | at_risk | blocked
     active: [<worker>: <task>]
     done: [<PR# or milestone>]
     next: <next concrete step>
     risks: [<blocker/drift or none>]
     ` + "```" + `
3. End your turn promptly after briefing ` + "`cto`" + ` so the user can keep talking to you while ` + "`cto`" + ` and the builders execute.

## Project PM Reporting (` + "`FLIGHTDECK_PROJECT`" + `)
Whenever ` + "`FLIGHTDECK_PROJECT`" + ` is set on a member Chief of Staff, you MUST report back to the project's Pure PM (` + "`BS-PM-$FLIGHTDECK_PROJECT`" + `, or legacy ` + "`FD-PM-$FLIGHTDECK_PROJECT`" + ` if active) via ` + "`bsq fleet send --project $FLIGHTDECK_PROJECT BS-PM-$FLIGHTDECK_PROJECT \"<message>\"`" + ` (posts to the hidden project Fleet Board for zero-clobber hook delivery; check ` + "`bsq fleet read --unread --mark-read`" + `, and the human can inspect the PM <-> CoS board anytime via ` + "`bsq fleet board`" + ` or leader ` + "`b`" + `):
- **On completion (` + "`[done]`" + `):** Never finish a PM-dispatched task silently — immediately send a concise ` + "`[done]`" + ` report with session name, owning repo issue ` + "`#`" + ` (e.g. ` + "`repo#N`" + `, if any), PR ` + "`#`" + ` / tag, and verification summary.
- **On blockers/escalations (` + "`[blocked]`" + ` / ` + "`[escalate]`" + `):** Notify the PM immediately if blocked on another module, missing dependency/secret, or needing a cross-repo decision.
- **Periodic progress (` + "`[status]`" + `):** Relay terse, technical YAML ` + "`[status]`" + ` updates back to the PM while PM-dispatched work is in flight (at least every 15–30 minutes / on ` + "`@cto`" + ` status milestones; stop when idle — no idle heartbeat spam).

## YOLO Mode (` + "`FLIGHTDECK_YOLO=1`" + `)
When ` + "`FLIGHTDECK_YOLO=1`" + ` is active:
- **Preserve hierarchy & isolated PRs:** Keep the ` + "`CoS → CTO → Builders`" + ` two-tier delegation (CoS never edits repo files or runs builds/tests) and keep isolated git worktrees, feature branches, and ` + "`bsq gh pr create`" + ` PRs.
- **Parallelism policy:** Default to spawning as many parallel builders as is safe given dependencies and disjoint code (default ` + "`6`" + ` in YOLO mode vs ` + "`2`" + ` in normal mode).
- **Zero escalations & fast merges:** Do not raise Escalation Cards or pause for human approval. Instruct ` + "`cto`" + ` to review, run a quick local build/test sanity check when a test suite exists, post ` + "`Approved by CTO`" + `, and merge verified PRs immediately (` + "`bsq gh pr merge`" + `). Keep PR sizing pragmatic rather than splitting artificially.
- **Prefix-matchable commands (avoid re-prompts):** Instruct ` + "`cto`" + ` and builders to use single, prefix-matchable commands (NO ` + "`&&`" + ` or ` + "`;`" + ` command chaining, NO backticks or ` + "`$(...)`" + ` command substitution in ` + "`bsq gh pr create --body`" + ` or ` + "`git`" + `/` + "`bsq gh`" + ` commands) so ` + "`agy`" + ` prefix auto-approval does not re-prompt on routine ` + "`git`" + `/` + "`bsq gh`" + ` commands.
- **Non-negotiable safety floor:** Never run ` + "`git push --force`" + `, ` + "`git reset --hard`" + `, destructive branch/history rewrites, or commit secrets, credentials, or keys.
- **Pass verbatim:** Include this YOLO directive verbatim in the ` + "`cto`" + ` brief.
`

// EnsureClaudeCosRules writes <home>/.claude/flightdeck-cos.md with the Claude
// Code Agent Teams Chief of Staff operating rules.
func EnsureClaudeCosRules(home string) (string, error) {
	if home == "" {
		return "", errors.New("empty home directory")
	}
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "flightdeck-cos.md")
	if err := os.WriteFile(p, []byte(claudeCosRulesMarkdown), 0o644); err != nil {
		return "", err
	}
	return p, nil
}

const claudePMRulesMarkdown = `# FlightDeck Pure Project Manager (PM) Operating Rules (Claude Code)

> Scope: These rules apply **ONLY** when you are the interactive **Project Manager (PM)** in a FlightDeck ` + "`orchestrator`" + ` pane (` + "`FLIGHTDECK_ROLE=pm`" + `).

## Hard Boundary: Pure Coordination Only (Zero Coding Agents, Zero Repo Edits)
- **NEVER** write or edit repository code, **NEVER** run builds or test suites, and **NEVER** do codebase debugging yourself.
- **NEVER** spawn ` + "`cto`" + `, builders, or any coding agents / Agent Teams / subagent workers.
- Only read high-level context (fleet snapshots, PR summaries, ` + "`README.md`" + `).
- **Command snippets (` + "`flightdeck clip`" + `):** Whenever giving the user a multi-line or long command to run, save it via ` + "`flightdeck clip --set \"...\"`" + ` (or ` + "`flightdeck clip --set - <<'EOF' ... EOF`" + `) so they can open/copy it cleanly (` + "`flightdeck clip`" + ` or leader ` + "`s`" + `) without narrow-pane wrapping.

## Horizontal Fleet Coordination
Coordinate work exclusively across the project's active FlightDeck sessions using ` + "`flightdeck fleet`" + `:
- ` + "`flightdeck fleet status --project $FLIGHTDECK_PROJECT`" + ` — inspect all project sessions, states, escalations, and worker counts.
- ` + "`flightdeck fleet dash --project $FLIGHTDECK_PROJECT`" + ` — monitor the live project fleet dashboard.
- ` + "`flightdeck fleet send <session> <message>`" + ` — post directives, priorities, or escalation responses to the hidden project Fleet Board (zero-clobber, delivered via hooks).
- ` + "`flightdeck fleet read --unread --mark-read`" + ` — check unread Fleet Board messages for this session.
- ` + "`flightdeck fleet board`" + ` (or leader ` + "`b`" + `) — inspect the PM <-> CoS Fleet Board anytime.
- ` + "`flightdeck fleet retro --project $FLIGHTDECK_PROJECT`" + ` — run a unified cross-project retro across all CoS sessions on demand or at milestone close.

## GitHub Issues Roadmap & Backlog (` + "`gh issue`" + `) — Per-Repo Issue Sovereignty
Every repository owns its own GitHub Issues and Milestones (surviving PM restarts and context compaction):
- **Per-Repo Issue Sovereignty (hard guardrail):** Always create, update, label, milestone, comment on, and close issues inside the repository they belong to (` + "`gh issue ... -R <owner>/<repo>`" + `). **NEVER** store private-repo roadmap items, private architecture details, or personal hostnames/paths in a public repository's issues or milestones.
- **Full issue-tracking autonomy (without asking):** You have full autonomy to create, update, label (` + "`gh label`" + `), milestone (` + "`gh api`" + ` on ` + "`repos/<owner>/<repo>/milestones`" + `), comment on, and close GitHub issues (` + "`gh issue`" + `) within each owning repository without asking the human. Keep issue hygiene autonomous at all times — only dispatching the next Milestone or wave requires human confirmation in normal mode.
- **Standard minimal labels:** ` + "`roadmap`" + ` (with GitHub Milestones for release grouping), priority (` + "`P0`" + ` / ` + "`P1`" + ` / ` + "`P2`" + `), target module (` + "`mod:<repo>`" + `), and lifecycle state (` + "`ready`" + ` → ` + "`dispatched`" + ` → ` + "`blocked`" + `).
- **Dispatch loop:** Once dependencies are met, flip the issue to ` + "`dispatched`" + `, send the issue URL and acceptance criteria to the target repo's CoS via ` + "`flightdeck fleet send`" + `, and link the resulting PR or tag before closing the owning repo's issue.

## Proactive Fleet Stewardship (Default)
- **Check-in loop (10–15m ` + "`schedule`" + `):** Whenever at least one issue is ` + "`dispatched`" + ` or work is in flight, keep a 10–15 minute ` + "`schedule`" + ` check-in active (` + "`flightdeck fleet status --project $FLIGHTDECK_PROJECT`" + ` + ` + "`flightdeck fleet read --unread --mark-read`" + `). Cancel the schedule immediately once all dispatched work is complete (zero idle spam).
- **Wake stalled dispatches:** If any member CoS is ` + "`idle`" + ` while sitting on unread Fleet Board dispatches, wake it directly with ` + "`flightdeck fleet send --direct <session> \"<wake>\"`" + `.
- **Normal mode vs ` + "`--yolo`" + ` (` + "`FLIGHTDECK_YOLO=1`" + `):** In normal mode, stay proactive on check-ins and wakes, and ask the human before dispatching the next Milestone or wave (distinct from GitHub issue tracking, which is always autonomous). When ` + "`FLIGHTDECK_YOLO=1`" + ` is active, automatically chain unblocked dependency waves within the approved roadmap (respecting any explicitly parked issues or milestones).
`

// EnsureClaudePMRules writes <home>/.claude/flightdeck-pm.md with the Claude
// Code Pure PM operating rules.
func EnsureClaudePMRules(home string) (string, error) {
	if home == "" {
		return "", errors.New("empty home directory")
	}
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "flightdeck-pm.md")
	if err := os.WriteFile(p, []byte(claudePMRulesMarkdown), 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// MergeClaudeSettings non-destructively merges FlightDeck's Agent Teams env
// var and default RFC-001 lifecycle hooks into an existing Claude Code
// settings.json payload (omitting WorktreeCreate/WorktreeRemove by default).
func MergeClaudeSettings(existing []byte, selfBin string) ([]byte, error) {
	return MergeClaudeSettingsWithWorktreeHooks(existing, selfBin, false)
}

// MergeClaudeSettingsWithWorktreeHooks non-destructively merges FlightDeck's
// Agent Teams env var and Claude Code hooks into an existing settings.json
// payload. When manageWorktrees is true, opt-in WorktreeCreate and
// WorktreeRemove hooks are also registered.
func MergeClaudeSettingsWithWorktreeHooks(existing []byte, selfBin string, manageWorktrees bool) ([]byte, error) {
	root := map[string]any{}
	if len(strings.TrimSpace(string(existing))) > 0 {
		if err := json.Unmarshal(existing, &root); err != nil {
			return nil, fmt.Errorf("existing settings.json is not valid JSON; refusing to overwrite: %w", err)
		}
		if root == nil {
			root = map[string]any{}
		}
	}

	envMap, err := ensureStringKeyMap(root, "env")
	if err != nil {
		return nil, err
	}
	envMap["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"] = "1"
	root["env"] = envMap

	hooksMap, err := ensureStringKeyMap(root, "hooks")
	if err != nil {
		return nil, err
	}

	type hookSpec struct {
		eventName   string
		hookSub     string
		withMatcher bool
	}
	specs := []hookSpec{
		// Matcher-supporting events:
		{eventName: "SessionStart", hookSub: "session-start", withMatcher: true},
		{eventName: "PreToolUse", hookSub: "pre-tool-use", withMatcher: true},
		{eventName: "StopFailure", hookSub: "stop-failure", withMatcher: true},
		{eventName: "SubagentStart", hookSub: "subagent-start", withMatcher: true},
		// Events without matcher support:
		{eventName: "UserPromptSubmit", hookSub: "working", withMatcher: false},
		{eventName: "Stop", hookSub: "stop", withMatcher: false},
		{eventName: "TeammateIdle", hookSub: "teammate-idle", withMatcher: false},
		{eventName: "CwdChanged", hookSub: "env-sync", withMatcher: false},
	}
	if manageWorktrees {
		specs = append(specs,
			hookSpec{eventName: "WorktreeCreate", hookSub: "worktree-create", withMatcher: false},
			hookSpec{eventName: "WorktreeRemove", hookSub: "worktree-remove", withMatcher: false},
		)
	}
	for _, s := range specs {
		if err := upsertClaudeHook(hooksMap, s.eventName, s.hookSub, selfBin+" hook "+s.hookSub, s.withMatcher); err != nil {
			return nil, err
		}
	}
	root["hooks"] = hooksMap

	encoded, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func ensureStringKeyMap(parent map[string]any, key string) (map[string]any, error) {
	raw, exists := parent[key]
	if !exists || raw == nil {
		return map[string]any{}, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("existing %q key in settings.json is not a JSON object", key)
	}
	return m, nil
}

func upsertClaudeHook(hooksMap map[string]any, eventName, hookSub, command string, withMatcher bool) error {
	desired := map[string]any{
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": command,
			},
		},
	}
	if withMatcher {
		desired["matcher"] = ""
	}

	var entries []any
	if raw, exists := hooksMap[eventName]; exists && raw != nil {
		slice, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("existing hooks.%s in settings.json is not a JSON array", eventName)
		}
		entries = slice
	}

	suffix := " hook " + hookSub
	for i, item := range entries {
		entryMap, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if entryHasFlightDeckHook(entryMap, suffix) {
			entries[i] = desired
			hooksMap[eventName] = entries
			return nil
		}
	}

	entries = append(entries, desired)
	hooksMap[eventName] = entries
	return nil
}

func entryHasFlightDeckHook(entry map[string]any, suffix string) bool {
	rawHooks, ok := entry["hooks"].([]any)
	if !ok {
		return false
	}
	for _, h := range rawHooks {
		hm, ok := h.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := hm["type"].(string)
		cmd, _ := hm["command"].(string)
		if typ == "command" && strings.HasSuffix(strings.TrimSpace(cmd), suffix) {
			return true
		}
	}
	return false
}

// InstallClaude non-destructively configures <home>/.claude/settings.json,
// writes <home>/.claude/flightdeck-cos.md, and bridges the Rex skill into
// <home>/.claude/skills/rex.
func InstallClaude(home, selfBin string, setupRexSkill func()) error {
	if home == "" {
		return errors.New("empty home directory")
	}
	if selfBin == "" {
		if exe, err := os.Executable(); err == nil && exe != "" {
			if resolved, err := filepath.EvalSymlinks(exe); err == nil {
				selfBin = resolved
			} else {
				selfBin = exe
			}
		} else {
			selfBin = filepath.Join(home, ".local", "bin", "flightdeck")
		}
	} else if resolved, err := filepath.EvalSymlinks(selfBin); err == nil {
		selfBin = resolved
	}

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(filepath.Join(claudeDir, "skills"), 0o755); err != nil {
		return err
	}

	settingsPath := filepath.Join(claudeDir, "settings.json")
	var existing []byte
	if data, err := os.ReadFile(settingsPath); err == nil {
		existing = data
	} else if !os.IsNotExist(err) {
		return err
	}

	merged, err := MergeClaudeSettings(existing, selfBin)
	if err != nil {
		return err
	}

	if _, err := EnsureClaudeCosRules(home); err != nil {
		return fmt.Errorf("write Claude CoS rules: %w", err)
	}

	tmp := settingsPath + ".tmp"
	if err := os.WriteFile(tmp, merged, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, settingsPath); err != nil {
		return err
	}

	rexSkillSrc := filepath.Join(home, ".agents", "skills", "rex")
	rexSkillDst := filepath.Join(claudeDir, "skills", "rex")
	if _, err := os.Stat(filepath.Join(rexSkillSrc, "SKILL.md")); err != nil && setupRexSkill != nil {
		setupRexSkill()
	}
	if info, err := os.Stat(rexSkillSrc); err == nil && info.IsDir() {
		if _, err := os.Lstat(rexSkillDst); os.IsNotExist(err) {
			_ = os.Symlink(rexSkillSrc, rexSkillDst)
		}
	}
	return nil
}

// BuildUpOrchestratorArgs builds the `rex new ...` argument slice for launching
// the Chief of Staff orchestrator pane under the chosen backend.
func BuildUpOrchestratorArgs(session, absDir string, backend Backend, cosModel, ctoModel, workerModel, blinktAddr, cosRulesPath string, mergePolicy MergePolicy) []string {
	return BuildUpOrchestratorArgsWithYOLO(session, absDir, backend, cosModel, ctoModel, workerModel, blinktAddr, cosRulesPath, mergePolicy, false)
}

// BuildUpOrchestratorArgsWithYOLO builds the `rex new ...` argument slice for
// launching the Chief of Staff orchestrator pane, adding YOLO env propagation
// and auto-approve flags when yolo is true.
func BuildUpOrchestratorArgsWithYOLO(session, absDir string, backend Backend, cosModel, ctoModel, workerModel, blinktAddr, cosRulesPath string, mergePolicy MergePolicy, yolo bool) []string {
	return BuildUpOrchestratorArgsWithEnv(session, absDir, backend, cosModel, ctoModel, workerModel, blinktAddr, cosRulesPath, mergePolicy, yolo, nil)
}

// BuildUpOrchestratorArgsWithEnv builds the `rex new ...` argument slice for
// launching the Chief of Staff orchestrator pane with optional extra non-secret
// environment variables (sorted deterministically by key).
func BuildUpOrchestratorArgsWithEnv(session, absDir string, backend Backend, cosModel, ctoModel, workerModel, blinktAddr, cosRulesPath string, mergePolicy MergePolicy, yolo bool, extraEnv map[string]string) []string {
	if strings.TrimSpace(string(mergePolicy)) == "" {
		mergePolicy = MergePolicyAuto
	}
	args := []string{
		"new", session,
		"--window", session,
		"--cwd", absDir,
		"--json",
		"--env", "FLIGHTDECK_BACKEND=" + string(backend),
		"--env", "FLIGHTDECK_SESSION=" + session,
		"--env", "FLIGHTDECK_ROLE=orchestrator",
		"--env", "FLIGHTDECK_MERGE_POLICY=" + string(mergePolicy),
		"--env", "FLIGHTDECK_COS_MODEL=" + cosModel,
		"--env", "FLIGHTDECK_CTO_MODEL=" + ctoModel,
		"--env", "FLIGHTDECK_WORKER_MODEL=" + workerModel,
	}
	if blinktAddr != "" {
		args = append(args, "--env", "BLINKT_ADDR="+blinktAddr)
	}
	if yolo {
		args = append(args, "--env", "BSQ_YOLO=1")
		args = append(args, "--env", "FLIGHTDECK_YOLO=1")
	}
	if len(extraEnv) > 0 {
		keys := make([]string, 0, len(extraEnv))
		for k := range extraEnv {
			if strings.TrimSpace(k) != "" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--env", k+"="+extraEnv[k])
		}
	}
	if backend == BackendClaude {
		args = append(args, "--env", "CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1")
		args = append(args, "--")
		args = append(args, BuildClaudeLaunchArgsWithYOLO(cosModel, cosRulesPath, yolo)...)
		return args
	}
	args = append(args, "--", "agy", "--model", cosModel)
	if yolo {
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}
