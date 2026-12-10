package flightdeck

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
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
		runSessionStartHook(raw, out, env)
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
		if unread := readUnreadFleetHookMessage(env); unread != "" {
			enc, _ := json.Marshal(map[string]string{"systemMessage": unread})
			_, _ = fmt.Fprintln(out, string(enc))
			return
		}
	}

	_, _ = fmt.Fprintln(out, "{}")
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

func runSessionStartHook(raw []byte, out io.Writer, env func(string) string) {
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
