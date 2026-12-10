package flightdeck

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gofastercloud/FlightDeck/internal/dash"
)

type hookPayload struct {
	TerminationReason        string `json:"terminationReason"`
	Error                    string `json:"error"`
	ConversationID           string `json:"conversationId"`
	ConversationIDSnake      string `json:"conversation_id"`
	ArtifactDirectoryPath    string `json:"artifactDirectoryPath"`
	ArtifactDirectorySnake   string `json:"artifact_directory_path"`
	TranscriptPath           string `json:"transcriptPath"`
	TranscriptPathSnake      string `json:"transcript_path"`
	NotificationType         string `json:"notification_type"`
	NotificationTypeCamel    string `json:"notificationType"`
	Type                     string `json:"type"`
	ToolCall                 struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
}

// RunHook handles Antigravity PreInvocation ("working"), Stop ("stop"), and
// PreToolUse ("guard") hooks.
// For "working"/"stop", it emits Rex OSC 7501 status sequences to ttyPath,
// mirrors Orchestrator state onto Blinkt!, and writes "{}\n" to out.
// For "guard", it blocks Chief of Staff edits to repository files while
// allowing artifact writes and allowing CTO/Builder /swarm workers.
func RunHook(event string, stdin io.Reader, out io.Writer, ttyPath string, env func(string) string) {
	runHookWithDeps(event, stdin, out, ttyPath, env, ctoRotationDeps{})
}

func runHookWithDeps(event string, stdin io.Reader, out io.Writer, ttyPath string, env func(string) string, deps ctoRotationDeps) {
	if event == "" {
		event = "working"
	}
	if env == nil {
		env = os.Getenv
	}
	if ttyPath == "" {
		ttyPath = "/dev/tty"
	}

	raw, _ := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if event == "guard" {
		runGuardHook(raw, out, env)
		return
	}
	if event == "session-start" {
		runSessionStartHookWithDeps(raw, out, env, deps)
		return
	}
	if isIdlePromptNotification(event, raw) {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}
	state := deriveHookState(event, raw)

	// Emit OSC 7501 to /dev/tty if writable, unless native OSC 7501 is enabled.
	if strings.TrimSpace(env("FLIGHTDECK_NATIVE_OSC7501")) != "1" {
		app := "agy"
		if strings.EqualFold(strings.TrimSpace(env("FLIGHTDECK_BACKEND")), string(BackendClaude)) {
			app = "claude"
		}
		if f, err := os.OpenFile(ttyPath, os.O_WRONLY|os.O_APPEND, 0); err == nil {
			_, _ = fmt.Fprintf(f, "\033]7501;state=%s:app=%s\033\\", state, app)
			_ = f.Close()
		}
	}

	// Mirror FlightDeck Orchestrator/PM state onto Blinkt! if inside an orchestrator pane.
	role := strings.TrimSpace(env("FLIGHTDECK_ROLE"))
	if session := ResolveSessionEnv(env); (role == "orchestrator" || role == "pm") && session != "" {
		c := dash.NewBlinktClient(env("BLINKT_ADDR"), session)
		c.Reachable = true // single fast POST/DELETE with 800ms timeout; fails silently if absent
		switch state {
		case "working":
			c.SetOrchestrator("pulse", "blue", 2.0, 20, 300, "working")
		case "done":
			c.SetOrchestrator("flash", "red", 0.6, 50, 300, "needs-response")
		case "error":
			c.SetOrchestrator("flash", "red", 0.35, 60, 300, "error")
		case "idle":
			c.ClearOrchestrator()
		}
	}

	if event == "working" {
		var parts []string
		if unread := readUnreadFleetHookMessage(env); unread != "" {
			parts = append(parts, unread)
		}
		if ctoNotice := checkCTORotationHookMessageWithDeps(env, deps); ctoNotice != "" {
			parts = append(parts, ctoNotice)
		}
		if len(parts) > 0 {
			enc, _ := json.Marshal(map[string]string{"systemMessage": strings.Join(parts, "\n\n")})
			_, _ = fmt.Fprintln(out, string(enc))
			return
		}
	}

	_, _ = fmt.Fprintln(out, "{}")
}

const (
	defaultCTOWarnCtxTokens   int64 = 150_000
	defaultCTORotateCtxTokens int64 = 200_000
)

// NextCTORosterName returns the next sequential CTO roster name (e.g. "cto" -> "cto-2",
// "cto-2" -> "cto-3", "cto-10" -> "cto-11"). Empty or unrecognised names fall back to "cto-2".
func NextCTORosterName(current string) string {
	s := strings.TrimSpace(current)
	if strings.EqualFold(s, "cto") {
		return "cto-2"
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "cto-") {
		if n, err := strconv.Atoi(s[4:]); err == nil && n >= 1 {
			return fmt.Sprintf("cto-%d", n+1)
		}
	}
	return "cto-2"
}

// HookStateDir returns the directory where FlightDeck hook dedupe state is persisted
// ($XDG_STATE_HOME/flightdeck/hooks or ~/.local/state/flightdeck/hooks).
func HookStateDir(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if xdg := strings.TrimSpace(getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "flightdeck", "hooks"), nil
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
	}
	return filepath.Join(home, ".local", "state", "flightdeck", "hooks"), nil
}

type ctoRotationDeps struct {
	scanBrain  func(dash.ScanOptions) dash.Snapshot
	scanClaude func(dash.ClaudeScanOptions) dash.Snapshot
	brainDir   string
	claudeDir  string
	workdir    string
	hooksDir   string
}

type ctoCtxHookState struct {
	Fired map[string]bool `json:"fired"`
}

func checkCTORotationHookMessage(env func(string) string) string {
	return checkCTORotationHookMessageWithDeps(env, ctoRotationDeps{})
}

func checkCTORotationHookMessageWithDeps(env func(string) string, deps ctoRotationDeps) string {
	if env == nil {
		env = os.Getenv
	}
	if strings.TrimSpace(env("FLIGHTDECK_ROLE")) != "orchestrator" {
		return ""
	}
	session := ResolveSessionEnv(env)
	if session == "" {
		return ""
	}

	warnThreshold := parsePositiveInt64Env(env("FLIGHTDECK_CTO_WARN_CTX"), defaultCTOWarnCtxTokens)
	rotateThreshold := parsePositiveInt64Env(env("FLIGHTDECK_CTO_ROTATE_CTX"), defaultCTORotateCtxTokens)

	workdir := strings.TrimSpace(deps.workdir)
	if workdir == "" {
		if wd, err := os.Getwd(); err == nil {
			workdir = wd
		}
	}

	var snap dash.Snapshot
	backend := strings.ToLower(strings.TrimSpace(env("FLIGHTDECK_BACKEND")))
	if backend == string(BackendClaude) {
		scanClaude := deps.scanClaude
		if scanClaude == nil {
			scanClaude = dash.ScanClaude
		}
		claudeDir := strings.TrimSpace(deps.claudeDir)
		if claudeDir == "" {
			claudeDir = dash.DefaultClaudeDir()
		}
		if claudeDir == "" {
			return ""
		}
		snap = scanClaude(dash.ClaudeScanOptions{
			ClaudeDir: claudeDir,
			Workdir:   workdir,
		})
	} else {
		scanBrain := deps.scanBrain
		if scanBrain == nil {
			scanBrain = dash.ScanBrain
		}
		brainDir := strings.TrimSpace(deps.brainDir)
		if brainDir == "" {
			brainDir = dash.DefaultBrainDir()
		}
		if brainDir == "" {
			return ""
		}
		snap = scanBrain(dash.ScanOptions{
			BrainDir:      brainDir,
			Session:       session,
			Workdir:       workdir,
			Role:          "orchestrator",
			StrictSession: true,
		})
	}

	var ctoAgents []dash.AgentSummary
	for _, a := range snap.Agents {
		if a.State == dash.StateKilled || strings.EqualFold(a.Role, "chief") {
			continue
		}
		if strings.EqualFold(a.Role, "cto") || isCTOName(a.Name) {
			ctoAgents = append(ctoAgents, a)
		}
	}
	if len(ctoAgents) == 0 {
		return ""
	}
	// Prefer highest context first so the most urgent live CTO is checked first.
	sort.SliceStable(ctoAgents, func(i, j int) bool {
		ci := effectiveAgentContextTokens(ctoAgents[i])
		cj := effectiveAgentContextTokens(ctoAgents[j])
		if ci != cj {
			return ci > cj
		}
		return ctoAgents[i].LastActivity.After(ctoAgents[j].LastActivity)
	})

	hooksDir := strings.TrimSpace(deps.hooksDir)
	if hooksDir == "" {
		var err error
		hooksDir, err = HookStateDir(env)
		if err != nil {
			hooksDir = ""
		}
	}
	var statePath string
	if hooksDir != "" {
		statePath = filepath.Join(hooksDir, SanitiseSessionName(session)+"-cto-ctx.json")
	}
	state := loadCTOCtxHookState(statePath)

	for _, a := range ctoAgents {
		ctxTokens := effectiveAgentContextTokens(a)
		var level, msg string
		nextCTO := NextCTORosterName(a.Name)
		switch {
		case ctxTokens >= rotateThreshold:
			level = "mandatory"
			msg = fmt.Sprintf(
				"MANDATORY CTO ROTATION: %s has reached %dk context tokens (>=%dk limit). Do NOT assign new work to %s. Once any in-flight builder/PR completes (or immediately if waiting), run swarm kill %s and swarm add %s with a concise handover brief.",
				a.Name, ctxTokens/1000, rotateThreshold/1000, a.Name, a.Name, nextCTO,
			)
		case ctxTokens >= warnThreshold:
			level = "warn"
			msg = fmt.Sprintf(
				"CTO CONTEXT WARNING: %s is at %dk tokens — plan rotation to %s at the next milestone/epic boundary.",
				a.Name, ctxTokens/1000, nextCTO,
			)
		default:
			continue
		}

		key := strings.ToLower(strings.TrimSpace(a.Name)) + ":" + level
		if state.Fired[key] {
			continue
		}
		state.Fired[key] = true
		saveCTOCtxHookState(statePath, state)
		return msg
	}
	return ""
}

func effectiveAgentContextTokens(a dash.AgentSummary) int64 {
	if a.LastContextTokens > 0 {
		return a.LastContextTokens
	}
	return a.MaxContextTokens
}

func parsePositiveInt64Env(raw string, fallback int64) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func loadCTOCtxHookState(path string) ctoCtxHookState {
	state := ctoCtxHookState{Fired: make(map[string]bool)}
	if path == "" {
		return state
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return state
	}
	var loaded ctoCtxHookState
	if err := json.Unmarshal(data, &loaded); err != nil || loaded.Fired == nil {
		return state
	}
	return loaded
}

func saveCTOCtxHookState(path string, state ctoCtxHookState) {
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, err := json.Marshal(state)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0o644)
}

func readUnreadFleetHookMessage(env func(string) string) string {
	role := strings.TrimSpace(env("FLIGHTDECK_ROLE"))
	if role != "orchestrator" && role != "pm" {
		return ""
	}
	project := strings.TrimSpace(env("FLIGHTDECK_PROJECT"))
	session := ResolveSessionEnv(env)
	if project == "" || session == "" {
		return ""
	}
	dir, err := FleetBoardDir(env)
	if err != nil {
		return ""
	}
	msgs, err := readUnreadFleetMessagesInDir(dir, project, session, true)
	if err != nil || len(msgs) == 0 {
		return ""
	}
	return FormatFleetUnreadHookMessage(project, msgs)
}

func deriveHookState(event string, raw []byte) string {
	if event != "stop" {
		return "working"
	}
	var p hookPayload
	_ = json.Unmarshal(raw, &p)

	if p.TerminationReason == "USER_CANCELED" {
		return "idle"
	}
	if strings.TrimSpace(p.Error) != "" {
		return "error"
	}
	switch p.TerminationReason {
	case "", "null", "NO_TOOL_CALL", "INJECTED_RESPONSE", "TERMINAL_STEP_TYPE", "model_stop":
		return "done"
	default:
		return "error"
	}
}

func runGuardHook(raw []byte, out io.Writer, env func(string) string) {
	// Pass-through: PreToolUse runs with shared coordinator context for swarm workers,
	// so blocking edit_file/write_file here blocks CTO and Builder workers.
	// CoS delegation is enforced via ~/.gemini/config/rules/flightdeck-cos.md + SessionStart.
	_, _ = fmt.Fprintln(out, "{}")
}

func isIdlePromptNotification(event string, raw []byte) bool {
	if strings.EqualFold(strings.TrimSpace(event), "idle_prompt") {
		return true
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return false
	}
	var p hookPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(p.NotificationType), "idle_prompt") ||
		strings.EqualFold(strings.TrimSpace(p.NotificationTypeCamel), "idle_prompt") ||
		strings.EqualFold(strings.TrimSpace(p.Type), "idle_prompt")
}

func runSessionStartHookWithDeps(raw []byte, out io.Writer, env func(string) string, deps ctoRotationDeps) {
	role := strings.TrimSpace(env("FLIGHTDECK_ROLE"))
	if role != "orchestrator" && role != "pm" {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}
	session := ResolveSessionEnv(env)
	if session == "" {
		session = "FlightDeck"
	}
	if role == "pm" {
		project := strings.TrimSpace(env("FLIGHTDECK_PROJECT"))
		if project == "" {
			project = "default"
		}
		stewardship := "In normal mode, run 10–15m `schedule` check-ins (`flightdeck fleet status` + `flightdeck fleet read --unread --mark-read`) while work is in flight, wake idle CoS sessions sitting on unread dispatches via `flightdeck fleet send --direct`, cancel the timer once all dispatched work is complete, and ask the human before dispatching the next Milestone/wave."
		if ResolveYOLOEnv(env) {
			stewardship = "YOLO MODE ACTIVE (FLIGHTDECK_YOLO=1): Run 10–15m `schedule` check-ins (`flightdeck fleet status` + `flightdeck fleet read --unread --mark-read`) while work is in flight, wake idle CoS sessions via `flightdeck fleet send --direct`, cancel the timer once all dispatched work is complete, and auto-chain unblocked dependency waves within the approved roadmap (respecting any explicitly parked issues/milestones)."
		}
		msg := fmt.Sprintf(
			"FLIGHTDECK_ROLE=pm is ACTIVE (session: %s, project: %s). "+
				"You are the Pure Project Manager (PM) — obey ~/.gemini/config/rules/flightdeck-pm.md strictly: "+
				"NEVER write or edit repository files, NEVER run builds or test suites, and NEVER spawn `cto`, builders, `qa-builder`, or any `/swarm` workers (`swarm add` is strictly forbidden). "+
				"Manage the roadmap via Master-repo GitHub Issues (`gh issue`, labels `roadmap`, `P0`/`P1`/`P2`, `mod:<repo>`, `ready`/`dispatched`/`blocked`) and coordinate horizontally across project sessions via `flightdeck fleet status`, `flightdeck fleet dash`, `flightdeck fleet send <session> <message>`, `flightdeck fleet read --unread --mark-read`, and `flightdeck fleet retro --project $FLIGHTDECK_PROJECT`. "+
				"%s",
			session, project, stewardship,
		)
		if unread := readUnreadFleetHookMessage(env); unread != "" {
			msg += "\n\n" + unread
		}
		resp := map[string]any{
			"injectSteps": []map[string]any{
				{
					"systemMessage": map[string]string{
						"systemMessage": msg,
					},
				},
			},
		}
		enc, _ := json.Marshal(resp)
		_, _ = fmt.Fprintln(out, string(enc))
		return
	}
	ctoModel := strings.TrimSpace(env("FLIGHTDECK_CTO_MODEL"))
	if ctoModel == "" {
		ctoModel = "gemini-4-neon-high"
	}
	workerModel := strings.TrimSpace(env("FLIGHTDECK_WORKER_MODEL"))
	if workerModel == "" {
		workerModel = "gemini-4-hydrogen-medium"
	}
	mergePolicy := strings.ToLower(strings.TrimSpace(env("FLIGHTDECK_MERGE_POLICY")))
	if mergePolicy == "" {
		mergePolicy = string(MergePolicyAuto)
	}
	var policyGuidance string
	if ResolveYOLOEnv(env) {
		mergePolicy = "yolo"
		policyGuidance = "YOLO MODE ACTIVE (FLIGHTDECK_YOLO=1): Keep the CoS → CTO → Builders hierarchy (never edit repo files or run builds/tests as CoS) and keep isolated workspace: \"share\" worktrees, feature branches, and `gh pr create` PRs. " +
			"Relax ceremony: zero escalations, no Escalation Cards, pragmatic PR sizing; instruct `cto` to run a quick local build/test sanity check when a test suite exists, post `Approved by CTO`, and merge verified PRs immediately. " +
			"Non-negotiable safety floor: NEVER run `git push --force`, `git reset --hard`, destructive branch/history rewrites, or commit secrets, credentials, or keys. " +
			"Pass this YOLO directive verbatim in the `cto` brief."
	} else {
		switch MergePolicy(mergePolicy) {
		case MergePolicyCIGreen:
			policyGuidance = "CTO must wait for GitHub CI checks (`gh pr checks`) to pass in addition to local checks before `gh pr merge`."
		case MergePolicyHumanApproval:
			policyGuidance = "CTO must never run `gh pr merge` autonomously; after verifying each PR, CTO must escalate to `@coordinator` (CoS / human) for explicit human approval."
		default:
			mergePolicy = string(MergePolicyAuto)
			policyGuidance = "CTO may merge verified, in-scope PRs directly once checks pass (escalating breaking/security/infra/ambiguous changes)."
		}
	}

	project := strings.TrimSpace(env("FLIGHTDECK_PROJECT"))
	projectHeader := ""
	projectDirective := ""
	if project != "" {
		projectHeader = fmt.Sprintf(", project: %s", project)
		projectDirective = fmt.Sprintf(
			" Project PM reporting is ACTIVE: report `[done]`, `[blocked]`/`[escalate]`, and periodic `[status]` updates back to `FD-PM-%s` via `flightdeck fleet send --project %s FD-PM-%s \"<message>\"` (posts to the shared Fleet Board without clobbering prompts; never finish PM-dispatched tasks silently).",
			project, project, project,
		)
	}

	msg := fmt.Sprintf(
		"FLIGHTDECK_ROLE=orchestrator is ACTIVE (session: %s%s, CTO model: %s, Builder model: %s). "+
			"Merge policy: %s — %s "+
			"If you are a /swarm worker (cto or builder), ignore this message. "+
			"Otherwise, you ARE the interactive FlightDeck Chief of Staff (CoS): obey ~/.gemini/config/rules/flightdeck-cos.md strictly — "+
			"NEVER edit repository files or run builds/tests yourself; delegate ALL engineering work to a persistent `cto` /swarm worker via `swarm` (action: \"add\", name: \"cto\", model: %q).%s",
		session, projectHeader, ctoModel, workerModel, mergePolicy, policyGuidance, ctoModel, projectDirective,
	)
	if unread := readUnreadFleetHookMessage(env); unread != "" {
		msg += "\n\n" + unread
	}
	if ctoNotice := checkCTORotationHookMessageWithDeps(env, deps); ctoNotice != "" {
		msg += "\n\n" + ctoNotice
	}
	resp := map[string]any{
		"injectSteps": []map[string]any{
			{
				"systemMessage": map[string]string{
					"systemMessage": msg,
				},
			},
		},
	}
	enc, _ := json.Marshal(resp)
	_, _ = fmt.Fprintln(out, string(enc))
}
