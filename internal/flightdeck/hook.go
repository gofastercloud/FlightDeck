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
	"time"

	"github.com/gofastercloud/FlightDeck/internal/dash"
)

type hookPayload struct {
	TerminationReason      string   `json:"terminationReason"`
	Error                  string   `json:"error"`
	ConversationID         string   `json:"conversationId"`
	ConversationIDSnake    string   `json:"conversation_id"`
	ArtifactDirectoryPath  string   `json:"artifactDirectoryPath"`
	ArtifactDirectorySnake string   `json:"artifact_directory_path"`
	TranscriptPath         string   `json:"transcriptPath"`
	TranscriptPathSnake    string   `json:"transcript_path"`
	NotificationType       string   `json:"notification_type"`
	NotificationTypeCamel  string   `json:"notificationType"`
	Type                   string   `json:"type"`
	Cwd                    string   `json:"cwd"`
	WorkspacePaths         []string `json:"workspacePaths"`
	ContinuationActive     bool     `json:"continuationActive"` // Antigravity Stop hook loop guard
	StopHookActive         bool     `json:"stop_hook_active"`   // Claude Code Stop hook loop guard
	ToolCall               struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
}

type hookDeps struct {
	scanBrain  func(dash.ScanOptions) dash.Snapshot
	scanClaude func(dash.ClaudeScanOptions) dash.Snapshot
	brainDir   string
	claudeDir  string
	workdir    string
	boardsDir  string
	hooksDir   string
	now        func() time.Time
}

type pmReportHookState struct {
	LastDispatchSeq int64     `json:"last_dispatch_seq"`
	LastRemindedAt  time.Time `json:"last_reminded_at"`
}

type ctoCtxHookState struct {
	Fired map[string]bool `json:"fired"`
}

// HookStateDir returns the directory where hook state files are stored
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

func resolveHookWorkdir(p hookPayload, fallback string) string {
	if wd := strings.TrimSpace(fallback); wd != "" {
		return wd
	}
	if wd := strings.TrimSpace(p.Cwd); wd != "" {
		return wd
	}
	for _, wp := range p.WorkspacePaths {
		if wd := strings.TrimSpace(wp); wd != "" {
			return wd
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

// RunHook handles Antigravity PreInvocation ("working"), Stop ("stop"), and
// PreToolUse ("guard") hooks.
// For "working"/"stop", it emits Rex OSC 7501 status sequences to ttyPath,
// mirrors Orchestrator state onto Blinkt!, and writes "{}\n" (or a Stop hook
// reminder decision) to out.
// For "guard", it blocks Chief of Staff edits to repository files while
// allowing artifact writes and allowing CTO/Builder /swarm workers.
func RunHook(event string, stdin io.Reader, out io.Writer, ttyPath string, env func(string) string) {
	runHookWithDeps(event, stdin, out, ttyPath, env, hookDeps{})
}

func runHookWithDeps(event string, stdin io.Reader, out io.Writer, ttyPath string, env func(string) string, deps hookDeps) {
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
	var p hookPayload
	if len(strings.TrimSpace(string(raw))) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	if event == "guard" {
		runGuardHook(raw, out, env)
		return
	}
	if event == "session-start" {
		runSessionStartHookWithDeps(p, out, env, deps)
		return
	}
	if isIdlePromptPayload(event, p) {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}
	state := deriveHookStateFromPayload(event, p)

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
		msgs, unread := readUnreadFleetHookMessagesWithDeps(env, deps)
		dispatchSeq := latestIncomingDispatchSeq(msgs, ResolveSessionEnv(env))
		ctoNotice := checkCTORotationHookMessageWithDeps(p, env, deps, dispatchSeq)
		if joined := joinNonEmpty("\n\n", unread, ctoNotice); joined != "" {
			enc, _ := json.Marshal(map[string]string{"systemMessage": joined})
			_, _ = fmt.Fprintln(out, string(enc))
			return
		}
	}

	if event == "stop" {
		if reason := pmReportReminder(p, state, env, deps); reason != "" {
			decision := "continue"
			if strings.EqualFold(strings.TrimSpace(env("FLIGHTDECK_BACKEND")), string(BackendClaude)) {
				decision = "block"
			}
			enc, _ := json.Marshal(map[string]string{
				"decision": decision,
				"reason":   reason,
			})
			_, _ = fmt.Fprintln(out, string(enc))
			return
		}
	}

	_, _ = fmt.Fprintln(out, "{}")
}

func pmReportReminder(p hookPayload, state string, env func(string) string, deps hookDeps) string {
	if state != "done" {
		return ""
	}
	if strings.TrimSpace(env("FLIGHTDECK_ROLE")) != "orchestrator" {
		return ""
	}
	project := strings.TrimSpace(env("FLIGHTDECK_PROJECT"))
	session := ResolveSessionEnv(env)
	if project == "" || session == "" {
		return ""
	}

	if p.ContinuationActive || p.StopHookActive {
		return ""
	}

	workdir := resolveHookWorkdir(p, deps.workdir)
	if !ResolveBoolConfig(nil, workdir, EnvPMReportReminder, DefaultPMReportReminder, env) {
		return ""
	}

	boardsDir := deps.boardsDir
	if boardsDir == "" {
		var err error
		boardsDir, err = FleetBoardDir(env)
		if err != nil {
			return ""
		}
	}

	cursor := readFleetBoardCursor(boardsDir, project, session)
	if cursor <= 0 {
		return ""
	}

	msgs, err := readFleetMessagesInDir(boardsDir, project, 0, "")
	if err != nil || len(msgs) == 0 {
		return ""
	}

	dispatch, found := latestReadPMDispatch(msgs, cursor, session)
	if !found {
		return ""
	}

	closed, lastStatusTime := inspectDispatchReplies(msgs, dispatch.Seq, session)
	if closed {
		return ""
	}

	now := time.Now()
	if deps.now != nil {
		now = deps.now()
	}
	cooldown := ResolveDurationConfig(nil, workdir, EnvPMReportCooldown, DefaultPMReportCooldown, true, env)

	hooksDir := deps.hooksDir
	if hooksDir == "" {
		hooksDir, err = HookStateDir(env)
		if err != nil {
			return ""
		}
	}
	statePath := filepath.Join(hooksDir, SanitiseSessionName(session)+"-pm-report.json")
	if prev, ok := readPMReportHookState(statePath); ok {
		if prev.LastDispatchSeq == dispatch.Seq && !prev.LastRemindedAt.IsZero() && cooldown > 0 && now.Sub(prev.LastRemindedAt) < cooldown {
			return ""
		}
	}

	activeWorkers := countActiveHookWorkers(workdir, session, now, env, deps)
	lastProgress, _ := time.Parse(time.RFC3339Nano, dispatch.TS)
	if lastStatusTime.After(lastProgress) {
		lastProgress = lastStatusTime
	}
	if activeWorkers > 0 && !lastProgress.IsZero() && cooldown > 0 && now.Sub(lastProgress) < cooldown {
		return ""
	}

	_ = writePMReportHookState(statePath, pmReportHookState{
		LastDispatchSeq: dispatch.Seq,
		LastRemindedAt:  now,
	})

	return fmt.Sprintf(
		"[FlightDeck PM Reminder] You read PM dispatch #%d without posting a [done] or [blocked] reply to FD-PM-%s. "+
			"Before going idle, report completion or current status via: flightdeck fleet send --project %s FD-PM-%s \"[done] <summary>\" (or \"[status] ...\" if work is still in progress).",
		dispatch.Seq, project, project, project,
	)
}

func readFleetBoardCursor(boardsDir, project, session string) int64 {
	raw, err := os.ReadFile(FleetBoardCursorPath(boardsDir, project, session))
	if err != nil {
		return 0
	}
	cursor, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || cursor <= 0 {
		return 0
	}
	return cursor
}

func latestReadPMDispatch(msgs []FleetBoardMessage, cursor int64, session string) (FleetBoardMessage, bool) {
	var latest FleetBoardMessage
	var found bool
	for _, m := range msgs {
		if m.Seq > cursor {
			continue
		}
		if m.To != session && m.To != "@all" {
			continue
		}
		if strings.EqualFold(m.From, session) {
			continue
		}
		if !IsDispatchMessage(m.Text) {
			continue
		}
		if !found || m.Seq > latest.Seq {
			latest = m
			found = true
		}
	}
	return latest, found
}

func inspectDispatchReplies(msgs []FleetBoardMessage, dispatchSeq int64, session string) (closed bool, lastStatusTime time.Time) {
	for _, m := range msgs {
		if m.Seq <= dispatchSeq || !strings.EqualFold(m.From, session) {
			continue
		}
		lower := strings.ToLower(m.Text)
		if strings.Contains(lower, "[done]") || strings.Contains(lower, "[blocked]") {
			return true, time.Time{}
		}
		if strings.Contains(lower, "[status]") {
			if ts, err := time.Parse(time.RFC3339Nano, m.TS); err == nil && ts.After(lastStatusTime) {
				lastStatusTime = ts
			}
		}
	}
	return false, lastStatusTime
}

func countActiveHookWorkers(workdir, session string, now time.Time, env func(string) string, deps hookDeps) int {
	return scanHookSnapshot(workdir, session, now, env, deps).ActiveWorkers
}

func scanHookSnapshot(workdir, session string, now time.Time, env func(string) string, deps hookDeps) dash.Snapshot {
	if strings.EqualFold(strings.TrimSpace(env("FLIGHTDECK_BACKEND")), string(BackendClaude)) {
		claudeDir := deps.claudeDir
		if claudeDir == "" {
			claudeDir = dash.DefaultClaudeDir()
		}
		opts := dash.ClaudeScanOptions{
			ClaudeDir: claudeDir,
			Workdir:   workdir,
			Now:       now,
		}
		if deps.scanClaude != nil {
			return deps.scanClaude(opts)
		}
		if claudeDir != "" {
			if info, err := os.Stat(claudeDir); err == nil && info.IsDir() {
				return dash.ScanClaude(opts)
			}
		}
		return dash.Snapshot{}
	}

	brainDir := deps.brainDir
	if brainDir == "" {
		brainDir = dash.DefaultBrainDir()
	}
	opts := dash.ScanOptions{
		BrainDir:      brainDir,
		Session:       session,
		Workdir:       workdir,
		Role:          "orchestrator",
		StrictSession: true,
		Now:           now,
	}
	if deps.scanBrain != nil {
		return deps.scanBrain(opts)
	}
	if brainDir != "" {
		if info, err := os.Stat(brainDir); err == nil && info.IsDir() {
			return dash.ScanBrain(opts)
		}
	}
	return dash.Snapshot{}
}

func readPMReportHookState(path string) (pmReportHookState, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return pmReportHookState{}, false
	}
	var st pmReportHookState
	if err := json.Unmarshal(raw, &st); err != nil {
		return pmReportHookState{}, false
	}
	return st, true
}

func writePMReportHookState(path string, st pmReportHookState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func readUnreadFleetHookMessage(env func(string) string) string {
	_, formatted := readUnreadFleetHookMessagesWithDeps(env, hookDeps{})
	return formatted
}

func readUnreadFleetHookMessagesWithDeps(env func(string) string, deps hookDeps) ([]FleetBoardMessage, string) {
	role := strings.TrimSpace(env("FLIGHTDECK_ROLE"))
	if role != "orchestrator" && role != "pm" {
		return nil, ""
	}
	project := strings.TrimSpace(env("FLIGHTDECK_PROJECT"))
	session := ResolveSessionEnv(env)
	if project == "" || session == "" {
		return nil, ""
	}
	dir := deps.boardsDir
	if dir == "" {
		var err error
		dir, err = FleetBoardDir(env)
		if err != nil {
			return nil, ""
		}
	}
	msgs, err := readUnreadFleetMessagesInDir(dir, project, session, true)
	if err != nil || len(msgs) == 0 {
		return nil, ""
	}
	return msgs, FormatFleetUnreadHookMessage(project, msgs)
}

// NextCTORosterName returns the next sequential CTO roster name (e.g. "cto" -> "cto-2",
// "cto-2" -> "cto-3"). Empty or unrecognised names fall back to "cto-2".
func NextCTORosterName(current string) string {
	lower := strings.ToLower(strings.TrimSpace(current))
	if lower == "cto" {
		return "cto-2"
	}
	if strings.HasPrefix(lower, "cto-") {
		if n, err := strconv.Atoi(strings.TrimPrefix(lower, "cto-")); err == nil && n >= 1 {
			return fmt.Sprintf("cto-%d", n+1)
		}
	}
	return "cto-2"
}

func effectiveAgentContextTokens(a dash.AgentSummary) int64 {
	if a.LastContextTokens > 0 {
		return a.LastContextTokens
	}
	return a.MaxContextTokens
}

func latestIncomingDispatchSeq(msgs []FleetBoardMessage, session string) int64 {
	var maxSeq int64
	for _, m := range msgs {
		if strings.EqualFold(m.From, session) || !IsDispatchMessage(m.Text) {
			continue
		}
		if m.Seq > maxSeq {
			maxSeq = m.Seq
		}
	}
	return maxSeq
}

func readCTOCtxHookState(path string) ctoCtxHookState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ctoCtxHookState{Fired: make(map[string]bool)}
	}
	var st ctoCtxHookState
	if err := json.Unmarshal(raw, &st); err != nil || st.Fired == nil {
		return ctoCtxHookState{Fired: make(map[string]bool)}
	}
	return st
}

func writeCTOCtxHookState(path string, st ctoCtxHookState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func checkCTORotationHookMessageWithDeps(p hookPayload, env func(string) string, deps hookDeps, dispatchSeq int64) string {
	if strings.TrimSpace(env("FLIGHTDECK_ROLE")) != "orchestrator" {
		return ""
	}
	session := ResolveSessionEnv(env)
	if session == "" {
		return ""
	}

	workdir := resolveHookWorkdir(p, deps.workdir)
	warnThreshold := ResolveInt64Config(0, workdir, EnvCTOWarnCtx, DefaultCTOWarnCtx, env)
	rotateThreshold := ResolveInt64Config(0, workdir, EnvCTORotateCtx, DefaultCTORotateCtx, env)

	now := time.Now()
	if deps.now != nil {
		now = deps.now()
	}
	snap := scanHookSnapshot(workdir, session, now, env, deps)

	var ctos []dash.AgentSummary
	for _, a := range snap.Agents {
		if a.State == dash.StateKilled {
			continue
		}
		if strings.EqualFold(a.Role, "chief") || strings.EqualFold(a.Role, "pm") {
			continue
		}
		if strings.EqualFold(a.Role, "cto") || isCTOName(a.Name) {
			ctos = append(ctos, a)
		}
	}
	if len(ctos) == 0 {
		return ""
	}

	sort.SliceStable(ctos, func(i, j int) bool {
		ci := effectiveAgentContextTokens(ctos[i])
		cj := effectiveAgentContextTokens(ctos[j])
		if ci != cj {
			return ci > cj
		}
		return ctos[i].LastActivity.After(ctos[j].LastActivity)
	})

	hooksDir := deps.hooksDir
	if hooksDir == "" {
		var err error
		hooksDir, err = HookStateDir(env)
		if err != nil {
			return ""
		}
	}
	statePath := filepath.Join(hooksDir, SanitiseSessionName(session)+"-cto-ctx.json")
	state := readCTOCtxHookState(statePath)

	for _, a := range ctos {
		ctxTokens := effectiveAgentContextTokens(a)
		nextCTO := NextCTORosterName(a.Name)
		nameLower := strings.ToLower(strings.TrimSpace(a.Name))

		var key, msg string
		if dispatchSeq > 0 {
			switch {
			case ctxTokens >= rotateThreshold:
				key = fmt.Sprintf("%s:dispatch:%d", nameLower, dispatchSeq)
				msg = fmt.Sprintf(
					"EPIC BOUNDARY — MANDATORY CTO ROTATION: New PM [dispatch] (#%d) received while %s is at %dk context tokens (>=%dk limit). Rotate BEFORE starting the new epic: run swarm kill %s and swarm add %s with a fresh brief for this dispatch.",
					dispatchSeq, a.Name, ctxTokens/1000, rotateThreshold/1000, a.Name, nextCTO,
				)
			case ctxTokens >= warnThreshold:
				key = fmt.Sprintf("%s:dispatch:%d", nameLower, dispatchSeq)
				msg = fmt.Sprintf(
					"EPIC BOUNDARY — PROACTIVE CTO ROTATION RECOMMENDED: New PM [dispatch] (#%d) received while %s is at %dk context tokens (>=%dk warning threshold). Rotate BEFORE starting this new epic: run swarm kill %s and swarm add %s so the new epic starts with clean context.",
					dispatchSeq, a.Name, ctxTokens/1000, warnThreshold/1000, a.Name, nextCTO,
				)
			default:
				continue
			}
		} else {
			switch {
			case ctxTokens >= rotateThreshold:
				key = nameLower + ":mandatory"
				msg = fmt.Sprintf(
					"MANDATORY CTO ROTATION: %s has reached %dk context tokens (>=%dk limit). Do NOT assign new work to %s. Once any in-flight builder/PR completes (or immediately if waiting), run swarm kill %s and swarm add %s with a concise handover brief.",
					a.Name, ctxTokens/1000, rotateThreshold/1000, a.Name, a.Name, nextCTO,
				)
			case ctxTokens >= warnThreshold:
				key = nameLower + ":warn"
				msg = fmt.Sprintf(
					"CTO CONTEXT WARNING: %s is at %dk tokens (>=%dk threshold) — plan rotation to %s at the next milestone/epic boundary.",
					a.Name, ctxTokens/1000, warnThreshold/1000, nextCTO,
				)
			default:
				continue
			}
		}

		if state.Fired[key] {
			continue
		}
		state.Fired[key] = true
		_ = writeCTOCtxHookState(statePath, state)
		return msg
	}
	return ""
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

func deriveHookStateFromPayload(event string, p hookPayload) string {
	if event != "stop" {
		return "working"
	}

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

func isIdlePromptPayload(event string, p hookPayload) bool {
	if strings.EqualFold(strings.TrimSpace(event), "idle_prompt") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(p.NotificationType), "idle_prompt") ||
		strings.EqualFold(strings.TrimSpace(p.NotificationTypeCamel), "idle_prompt") ||
		strings.EqualFold(strings.TrimSpace(p.Type), "idle_prompt")
}

func runSessionStartHookWithDeps(p hookPayload, out io.Writer, env func(string) string, deps hookDeps) {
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
		if _, unread := readUnreadFleetHookMessagesWithDeps(env, deps); unread != "" {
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
	msgs, unread := readUnreadFleetHookMessagesWithDeps(env, deps)
	dispatchSeq := latestIncomingDispatchSeq(msgs, ResolveSessionEnv(env))
	ctoNotice := checkCTORotationHookMessageWithDeps(p, env, deps, dispatchSeq)
	if extra := joinNonEmpty("\n\n", unread, ctoNotice); extra != "" {
		msg += "\n\n" + extra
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
