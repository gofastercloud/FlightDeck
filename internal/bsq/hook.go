package bsq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/lsp"
)

type hookPayload struct {
	TerminationReason      string         `json:"terminationReason"`
	Error                  string         `json:"error"`
	ConversationID         string         `json:"conversationId"`
	ConversationIDSnake    string         `json:"conversation_id"`
	SessionID              string         `json:"session_id"`
	HookEventName          string         `json:"hook_event_name"`
	ToolName               string         `json:"tool_name"`
	ToolInput              map[string]any `json:"tool_input"`
	ToolUseID              string         `json:"tool_use_id"`
	AgentID                string         `json:"agent_id"`
	AgentType              string         `json:"agent_type"`
	Name                   string         `json:"name"`
	WorktreePath           string         `json:"worktree_path"`
	ArtifactDirectoryPath  string         `json:"artifactDirectoryPath"`
	ArtifactDirectorySnake string         `json:"artifact_directory_path"`
	TranscriptPath         string         `json:"transcriptPath"`
	TranscriptPathSnake    string         `json:"transcript_path"`
	NotificationType       string         `json:"notification_type"`
	NotificationTypeCamel  string         `json:"notificationType"`
	Type                   string         `json:"type"`
	Cwd                    string         `json:"cwd"`
	WorkspacePaths         []string       `json:"workspacePaths"`
	ContinuationActive     bool           `json:"continuationActive"` // Antigravity Stop hook loop guard
	StopHookActive         bool           `json:"stop_hook_active"`   // Claude Code Stop hook loop guard
	ToolCall               struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
}

type hookDeps struct {
	scanBrain             func(dash.ScanOptions) dash.Snapshot
	scanClaude            func(dash.ClaudeScanOptions) dash.Snapshot
	brainDir              string
	claudeDir             string
	workdir               string
	boardsDir             string
	hooksDir              string
	now                   func() time.Time
	approvalIPC           *ApprovalIPCStore
	approvalTimeout       time.Duration
	detectProjectRepos    func(project string, explicit []string, opts FleetOptions) []string
	repoVisibilityFetcher RepoVisibilityFetcher
}

type pmReportHookState struct {
	LastDispatchSeq int64     `json:"last_dispatch_seq"`
	LastRemindedAt  time.Time `json:"last_reminded_at"`
}

type ctoCtxHookState struct {
	Fired map[string]bool `json:"fired"`
}

// HookStateDir returns the directory where hook state files are stored
// ($XDG_STATE_HOME/bsq/hooks or ~/.local/state/bsq/hooks).
func HookStateDir(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if xdg := strings.TrimSpace(getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "bsq", "hooks"), nil
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
	}
	return filepath.Join(home, ".local", "state", "bsq", "hooks"), nil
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

// RunHook handles Antigravity and Claude Code lifecycle and policy hooks.
func RunHook(event string, stdin io.Reader, out io.Writer, ttyPath string, env func(string) string) {
	if event == "prepare-commit-msg" && len(os.Args) >= 4 && os.Args[1] == "hook" && os.Args[2] == "prepare-commit-msg" {
		RunHookWithArgs(event, os.Args[3:], stdin, out, ttyPath, env)
		return
	}
	runHookWithDeps(event, stdin, out, ttyPath, env, hookDeps{})
}

// RunHookWithArgs handles hook invocations that receive positional CLI arguments
// (such as `prepare-commit-msg <commit-msg-file> [commit-source] [sha]`).
func RunHookWithArgs(event string, args []string, stdin io.Reader, out io.Writer, ttyPath string, env func(string) string) {
	if event == "prepare-commit-msg" {
		var commitMsgFile, commitSource, sha string
		if len(args) > 0 {
			commitMsgFile = args[0]
		}
		if len(args) > 1 {
			commitSource = args[1]
		}
		if len(args) > 2 {
			sha = args[2]
		}
		_ = RunPrepareCommitMsgHook(commitMsgFile, commitSource, sha, "", env)
		return
	}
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
	switch event {
	case "guard", "pre-tool-use":
		runPreToolUseHookWithDeps(p, out, env, deps)
		return
	case "session-start":
		runSessionStartHookWithDeps(p, out, env, deps)
		return
	case "env-sync":
		runEnvSyncHookWithDeps(p, out, env, deps)
		return
	case "subagent-start":
		runSubagentStartHookWithDeps(p, out, env, deps)
		return
	case "worktree-create":
		runWorktreeCreateHookWithDeps(p, out, env, deps)
		return
	case "worktree-remove":
		runWorktreeRemoveHookWithDeps(p, out, env, deps)
		return
	case "stop-failure":
		runStopFailureHookWithDeps(p, out, ttyPath, env, deps)
		return
	case "teammate-idle":
		runTeammateIdleHookWithDeps(p, out, ttyPath, env, deps)
		return
	}
	if isIdlePromptPayload(event, p) {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}
	state := deriveHookStateFromPayload(event, p)

	emitOSC7501Status(ttyPath, state, env)
	mirrorBlinktOrchestratorState(state, env)

	if event == "working" {
		workdir := resolveHookWorkdir(p, deps.workdir)
		now := time.Now()
		if deps.now != nil {
			now = deps.now()
		}
		if _, isWorker := detectSwarmWorkerRole(p, workdir, env, now); !isWorker {
			msgs, unread := readUnreadFleetHookMessagesWithDeps(env, deps)
			dispatchSeq := latestIncomingDispatchSeq(msgs, ResolveSessionEnv(env))
			ctoNotice, cosNotice := checkContextNoticesWithDeps(p, env, deps, dispatchSeq)
			if joined := joinNonEmpty("\n\n", unread, ctoNotice, cosNotice); joined != "" {
				enc, _ := json.Marshal(map[string]string{"systemMessage": joined})
				_, _ = fmt.Fprintln(out, string(enc))
				return
			}
		}
	}

	if event == "stop" {
		if reason := pmReportReminder(p, state, env, deps); reason != "" {
			decision := "continue"
			if strings.EqualFold(LookupEnv(env, "BSQ_BACKEND"), string(BackendClaude)) {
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
	if LookupEnv(env, "BSQ_ROLE") != "orchestrator" {
		return ""
	}
	project := LookupEnv(env, "BSQ_PROJECT")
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

	pmTarget := PMSessionName(project)
	return fmt.Sprintf(
		"[BorderSquirrel PM Reminder] You read PM dispatch #%d without posting a [done] or [blocked] reply to %s. "+
			"Before going idle, report completion or current status via: bsq fleet send --project %s %s \"[done] <summary>\" (or \"[status] ...\" if work is still in progress).",
		dispatch.Seq, pmTarget, project, pmTarget,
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
	if strings.EqualFold(LookupEnv(env, "BSQ_BACKEND"), string(BackendClaude)) {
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

func writeHookStateAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-hook-state-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func writePMReportHookState(path string, st pmReportHookState) error {
	return writeHookStateAtomic(path, st)
}

func readUnreadFleetHookMessage(env func(string) string) string {
	_, formatted := readUnreadFleetHookMessagesWithDeps(env, hookDeps{})
	return formatted
}

func readUnreadFleetHookMessagesWithDeps(env func(string) string, deps hookDeps) ([]FleetBoardMessage, string) {
	role := LookupEnv(env, "BSQ_ROLE")
	if role != "orchestrator" && role != "pm" {
		return nil, ""
	}
	project := LookupEnv(env, "BSQ_PROJECT")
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
	// Never advance the Fleet Board read cursor from hook delivery; otherwise a
	// woken session running `bsq fleet read --unread --mark-read` immediately
	// after auto-wake sees an empty board. Track hook-injected seqs separately
	// under hooksDir to prevent re-injecting the same unread message on
	// subsequent hooks.
	msgs, err := readUnreadFleetMessagesInDir(dir, project, session, false)
	if err != nil || len(msgs) == 0 {
		return nil, ""
	}

	hooksDir := deps.hooksDir
	if hooksDir == "" {
		if hd, hdErr := HookStateDir(env); hdErr == nil {
			hooksDir = hd
		}
	}
	if hooksDir != "" {
		hookCursorPath := filepath.Join(hooksDir, SanitiseSessionName(project)+"-"+SanitiseSessionName(session)+"-fleet-hook.seq")
		var hookCursor int64
		if raw, readErr := os.ReadFile(hookCursorPath); readErr == nil {
			if parsed, parseErr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); parseErr == nil && parsed > 0 {
				hookCursor = parsed
			}
		}
		var fresh []FleetBoardMessage
		var maxSeq int64
		for _, m := range msgs {
			if m.Seq <= hookCursor {
				continue
			}
			fresh = append(fresh, m)
			if m.Seq > maxSeq {
				maxSeq = m.Seq
			}
		}
		if len(fresh) == 0 {
			return nil, ""
		}
		_ = writeFleetCursor(hookCursorPath, maxSeq)
		msgs = fresh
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
	return writeHookStateAtomic(path, st)
}

func checkContextNoticesWithDeps(p hookPayload, env func(string) string, deps hookDeps, dispatchSeq int64) (string, string) {
	if LookupEnv(env, "BSQ_ROLE") != "orchestrator" {
		return "", ""
	}
	session := ResolveSessionEnv(env)
	if session == "" {
		return "", ""
	}
	workdir := resolveHookWorkdir(p, deps.workdir)
	now := time.Now()
	if deps.now != nil {
		now = deps.now()
	}
	var cachedSnap *dash.Snapshot
	getSnap := func() dash.Snapshot {
		if cachedSnap == nil {
			s := scanHookSnapshot(workdir, session, now, env, deps)
			cachedSnap = &s
		}
		return *cachedSnap
	}
	ctoNotice := checkCTORotationHookMessageWithSnapshot(p, env, deps, dispatchSeq, getSnap)
	cosNotice := checkCoSHandoverHookMessageWithSnapshot(p, env, deps, getSnap)
	return ctoNotice, cosNotice
}

func checkCTORotationHookMessageWithDeps(p hookPayload, env func(string) string, deps hookDeps, dispatchSeq int64) string {
	return checkCTORotationHookMessageWithSnapshot(p, env, deps, dispatchSeq, nil)
}

func checkCTORotationHookMessageWithSnapshot(p hookPayload, env func(string) string, deps hookDeps, dispatchSeq int64, getSnap func() dash.Snapshot) string {
	if LookupEnv(env, "BSQ_ROLE") != "orchestrator" {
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
	var snap dash.Snapshot
	if getSnap != nil {
		snap = getSnap()
	} else {
		snap = scanHookSnapshot(workdir, session, now, env, deps)
	}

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

const cosHandoverMaxChars = 6000

type cosCtxHookState struct {
	LastFiredAt   time.Time `json:"last_fired_at"`
	LastThreshold int64     `json:"last_threshold"`
}

func readCoSCtxHookState(path string) cosCtxHookState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return cosCtxHookState{}
	}
	var st cosCtxHookState
	if err := json.Unmarshal(raw, &st); err != nil {
		return cosCtxHookState{}
	}
	return st
}

func checkCoSHandoverHookMessageWithDeps(p hookPayload, env func(string) string, deps hookDeps) string {
	return checkCoSHandoverHookMessageWithSnapshot(p, env, deps, nil)
}

func checkCoSHandoverHookMessageWithSnapshot(p hookPayload, env func(string) string, deps hookDeps, getSnap func() dash.Snapshot) string {
	if LookupEnv(env, "BSQ_ROLE") != "orchestrator" {
		return ""
	}
	session := ResolveSessionEnv(env)
	if session == "" {
		return ""
	}

	workdir := resolveHookWorkdir(p, deps.workdir)
	warnThreshold := ResolveCoSWarnCtx(0, workdir, env)
	if warnThreshold <= 0 {
		return ""
	}

	now := time.Now()
	if deps.now != nil {
		now = deps.now()
	}
	var snap dash.Snapshot
	if getSnap != nil {
		snap = getSnap()
	} else {
		snap = scanHookSnapshot(workdir, session, now, env, deps)
	}

	var bestCoS *dash.AgentSummary
	var bestTokens int64
	for i := range snap.Agents {
		a := snap.Agents[i]
		if a.State == dash.StateKilled {
			continue
		}
		if !strings.EqualFold(a.Role, "chief") && !strings.EqualFold(a.Role, "orchestrator") && !strings.EqualFold(a.Name, "coordinator") {
			continue
		}
		toks := effectiveAgentContextTokens(a)
		if bestCoS == nil || toks > bestTokens {
			cp := a
			bestCoS = &cp
			bestTokens = toks
		}
	}
	if bestCoS == nil || bestTokens < warnThreshold {
		return ""
	}

	hooksDir := deps.hooksDir
	if hooksDir == "" {
		var err error
		hooksDir, err = HookStateDir(env)
		if err != nil {
			return ""
		}
	}
	statePath := filepath.Join(hooksDir, SanitiseSessionName(session)+"-cos-ctx.json")
	state := readCoSCtxHookState(statePath)
	if !state.LastFiredAt.IsZero() && now.Sub(state.LastFiredAt) < DefaultPMReportCooldown && state.LastThreshold == warnThreshold {
		return ""
	}
	state.LastFiredAt = now
	state.LastThreshold = warnThreshold
	_ = writeHookStateAtomic(statePath, state)

	return formatCoSHandoverCapsule(session, bestTokens, warnThreshold, workdir, snap)
}

func formatCoSHandoverCapsule(session string, cosTokens, threshold int64, workdir string, snap dash.Snapshot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "COS CONTEXT HANDOVER BOUNDARY: Session %s CoS is at %dk context tokens (>=%dk threshold).\n", session, cosTokens/1000, threshold/1000)

	var activeWorkers []string
	var parkedItems []string
	for _, a := range snap.Agents {
		if a.State == dash.StateKilled {
			continue
		}
		if strings.EqualFold(a.Role, "chief") || strings.EqualFold(a.Role, "orchestrator") || strings.EqualFold(a.Name, "coordinator") {
			continue
		}
		toks := effectiveAgentContextTokens(a)
		activeWorkers = append(activeWorkers, fmt.Sprintf("%s (%s, %s, %dk)", a.Name, a.Role, a.State, toks/1000))
		if a.State == dash.StateBlocked {
			parkedItems = append(parkedItems, fmt.Sprintf("agent:%s (%s)", a.Name, a.State))
		}
	}
	if len(activeWorkers) > 0 {
		fmt.Fprintf(&b, "Active workers/CTOs: %s\n", strings.Join(activeWorkers, "; "))
	} else {
		b.WriteString("Active workers/CTOs: none\n")
	}

	if store, err := LoadMQStore(workdir); err == nil && len(store.Items) > 0 {
		sum := SummariseMQStore(store)
		var openPRs []string
		for _, item := range store.Items {
			if item.State != MQStateMerged {
				openPRs = append(openPRs, fmt.Sprintf("#%d(%s)", item.PRNumber, item.State))
			}
			if item.State == MQStateEjected || item.NeedsHumanAppr {
				parkedItems = append(parkedItems, fmt.Sprintf("PR #%d (%s)", item.PRNumber, item.State))
			}
		}
		verifying := sum.Precheck + sum.BatchVerify + sum.Bisecting + sum.Landing
		fmt.Fprintf(&b, "Merge Queue: queued=%d verifying=%d merged=%d ejected=%d", sum.Queued, verifying, sum.Merged, sum.Ejected)
		if len(openPRs) > 0 {
			fmt.Fprintf(&b, " [open: %s]", strings.Join(openPRs, ", "))
		}
		b.WriteString("\n")
	} else {
		b.WriteString("Merge Queue: empty\n")
	}

	if len(parkedItems) > 0 {
		fmt.Fprintf(&b, "Parked/escalated items: %s\n", strings.Join(parkedItems, "; "))
	} else {
		b.WriteString("Parked/escalated items: none\n")
	}

	b.WriteString("Next step: run /compact now or rotate CoS cleanly (bsq reset orchestrator) — active workers, MQ state, and Fleet Board cursors persist on disk with zero lost state.")

	out := b.String()
	if len(out) > cosHandoverMaxChars {
		const suffix = "\n... [truncated]"
		out = out[:cosHandoverMaxChars-len(suffix)] + suffix
	}
	return out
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

func emitOSC7501Status(ttyPath, state string, env func(string) string) {
	if LookupEnv(env, "BSQ_NATIVE_OSC7501") == "1" {
		return
	}
	if ttyPath == "" {
		ttyPath = "/dev/tty"
	}
	app := "agy"
	if strings.EqualFold(LookupEnv(env, "BSQ_BACKEND"), string(BackendClaude)) {
		app = "claude"
	}
	if f, err := os.OpenFile(ttyPath, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		_, _ = fmt.Fprintf(f, "\033]7501;state=%s:app=%s\033\\", state, app)
		_ = f.Close()
	}
}

func mirrorBlinktOrchestratorState(state string, env func(string) string) {
	role := LookupEnv(env, "BSQ_ROLE")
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
}

func detectHookAdapter(p hookPayload, env func(string) string) string {
	if strings.TrimSpace(p.ToolName) != "" || p.HookEventName == "PreToolUse" {
		return string(BackendClaude)
	}
	if strings.EqualFold(LookupEnv(env, "BSQ_BACKEND"), string(BackendClaude)) && strings.TrimSpace(p.ToolCall.Name) == "" {
		return string(BackendClaude)
	}
	return string(BackendAgy)
}

func runPreToolUseHookWithDeps(p hookPayload, out io.Writer, env func(string) string, deps hookDeps) {
	adapter := detectHookAdapter(p, env)
	workdir := resolveHookWorkdir(p, deps.workdir)

	toolName := strings.TrimSpace(p.ToolCall.Name)
	args := p.ToolCall.Args
	if strings.TrimSpace(p.ToolName) != "" {
		toolName = strings.TrimSpace(p.ToolName)
		args = p.ToolInput
	}

	strict := ResolveBoolConfig(nil, workdir, EnvStrictPolicy, DefaultStrictPolicy, env)
	var res RoleResolution
	dec := allowDecision()
	if strict {
		keyPath := ResolveGrantKeyPath("", workdir, env)
		key, _ := os.ReadFile(keyPath) // Never create key during hook evaluation.
		now := time.Now()
		if deps.now != nil {
			now = deps.now()
		}
		res = ResolveEffectiveRole(p.Cwd, p.WorkspacePaths, env, key, now)
		var orgForbiddenGlobs []string
		if orgPackDir := ResolveOrgPackDir("", workdir, env); orgPackDir != "" {
			pack, orgErr := LoadOrgPack(orgPackDir)
			if orgErr != nil {
				res.FailClosed = true
				res.DenyReason = fmt.Sprintf("org-pack load failed: %v", orgErr)
			} else if pack != nil {
				orgForbiddenGlobs = pack.Policy.ForbiddenGlobs
			}
		}
		var activeAcorn *acorn.Acorn
		if acornName := ResolveAcorn("", workdir, env); acornName != "" {
			var acornErr error
			activeAcorn, acornErr = LoadActiveAcorn(acornName, workdir, "", env)
			if acornErr != nil {
				res.FailClosed = true
				if res.DenyReason == "" {
					res.DenyReason = fmt.Sprintf("acorn load failed: %v", acornErr)
				}
			}
		}
		artifactDir := strings.TrimSpace(p.ArtifactDirectoryPath)
		if artifactDir == "" {
			artifactDir = strings.TrimSpace(p.ArtifactDirectorySnake)
		}
		req := PolicyRequest{
			Role:              res.Role,
			Grant:             res.Grant,
			FailClosed:        res.FailClosed,
			DenyReason:        res.DenyReason,
			Cwd:               workdir,
			ToolName:          toolName,
			Args:              args,
			MergePolicy:       MergePolicy(strings.ToLower(LookupEnv(env, "BSQ_MERGE_POLICY"))),
			AllowWildcardBind: ResolveBoolConfig(nil, workdir, EnvAllowWildcardBind, DefaultAllowWildcardBind, env),
			ScratchDir:        LookupEnv(env, "BSQ_SCRATCH_DIR"),
			ArtifactDir:       artifactDir,
			GrantKeyPath:      keyPath,
			HomeDir:           strings.TrimSpace(env("HOME")),
			XDGStateHome:      strings.TrimSpace(env("XDG_STATE_HOME")),
			OrgForbiddenGlobs: orgForbiddenGlobs,
		}
		ApplyAcornGrantDefaults(&req, activeAcorn)
		dec = EvaluatePolicy(req)
	}

	if !dec.Allowed {
		if maybeAwaitPreToolUseApprovalIPC(p, workdir, toolName, &dec, env, deps) {
			goto allowed
		}
		if adapter == string(BackendClaude) {
			_, _ = out.Write(FormatClaudePreToolUseOutput(dec, ""))
			return
		}
		_, _ = out.Write(FormatAgyPreToolUseOutput(dec))
		return
	}

allowed:
	if adapter == string(BackendClaude) {
		if updated := maybeInjectWorktreeEnvCommand(toolName, p.ToolInput, res.Grant, workdir, env); updated != "" {
			_, _ = out.Write(formatClaudePreToolUseUpdatedInput(p.ToolInput, updated))
		}
		// Canonical zero-opinion allow signal for Claude Code: empty stdout.
		return
	}

	_, _ = out.Write(FormatAgyPreToolUseOutput(dec))
}

func maybeAwaitPreToolUseApprovalIPC(p hookPayload, workdir, toolName string, dec *PolicyDecision, env func(string) string, deps hookDeps) bool {
	if dec == nil || dec.Allowed {
		return true
	}
	ipcEnabled := deps.approvalIPC != nil || ResolveBoolConfig(nil, workdir, "BSQ_APPROVAL_IPC", false, env)
	if !ipcEnabled {
		return false
	}

	store := deps.approvalIPC
	if store == nil {
		var ledgerStore *ledger.Store
		if ledgerDir := ResolveLedgerDir(workdir); ledgerDir != "" {
			if ls, _, err := ledger.Open(ledger.Options{Dir: ledgerDir, Fsync: ledger.FsyncCritical}); err == nil {
				ledgerStore = ls
				defer func() { _ = ls.Close() }()
			}
		}
		approvalsDir := ResolveApprovalsDir(workdir, env)
		var err error
		store, err = NewApprovalIPCStore(approvalsDir, ledgerStore)
		if err != nil {
			return false
		}
		defer func() { _ = store.Close() }()
	}

	session := strings.TrimSpace(LookupEnv(env, "BSQ_SESSION"))
	if session == "" {
		session = strings.TrimSpace(p.SessionID)
	}
	if session == "" {
		session = strings.TrimSpace(p.ConversationID)
	}
	if session == "" {
		session = strings.TrimSpace(p.ConversationIDSnake)
	}
	host := strings.TrimSpace(LookupEnv(env, "BSQ_HOST"))
	if host == "" {
		host, _ = os.Hostname()
	}
	pane := strings.TrimSpace(LookupEnv(env, "BSQ_BLOCK"))
	reqID := strings.TrimSpace(p.ToolUseID)
	if reqID == "" {
		reqID = fmt.Sprintf("%s:%s", toolName, dec.Reason)
	}

	rec, _, err := store.OpenApproval(ApprovalIPCRequest{
		Source:    "hook",
		Host:      host,
		Session:   session,
		Pane:      pane,
		Kind:      "permission",
		RequestID: reqID,
		Title:     fmt.Sprintf("PreToolUse %s", toolName),
		Summary:   dec.Reason,
	})
	if err != nil {
		return false
	}

	timeout := deps.approvalTimeout
	if timeout <= 0 {
		if raw := strings.TrimSpace(LookupEnv(env, "BSQ_APPROVAL_TIMEOUT")); raw != "" {
			if parsed, parseErr := time.ParseDuration(raw); parseErr == nil && parsed > 0 {
				timeout = parsed
			}
		}
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}

	res, err := store.WaitResolution(context.Background(), rec.ID, timeout)
	if err != nil || !res.Approved {
		if err != nil {
			dec.Reason = fmt.Sprintf("%s (approval wait: %v)", dec.Reason, err)
		} else if res.Note != "" {
			dec.Reason = fmt.Sprintf("%s (denied: %s)", dec.Reason, res.Note)
		}
		return false
	}

	*dec = allowDecision()
	return true
}

func maybeInjectWorktreeEnvCommand(toolName string, toolInput map[string]any, grant *WorktreeGrant, workdir string, env func(string) string) string {
	if toolName != "Bash" || toolInput == nil {
		return ""
	}
	if LookupEnv(env, "BSQ_PORT_BASE") != "" {
		return ""
	}
	cmd, _ := toolInput["command"].(string)
	if strings.TrimSpace(cmd) == "" || strings.Contains(cmd, envBSQFile) {
		return ""
	}
	envPath := findWorktreeEnvFile(grant, workdir)
	if envPath == "" {
		return ""
	}
	return fmt.Sprintf(". %q && %s", envPath, cmd)
}

func formatClaudePreToolUseUpdatedInput(toolInput map[string]any, updatedCommand string) []byte {
	if len(toolInput) <= 1 {
		return FormatClaudePreToolUseOutput(allowDecision(), updatedCommand)
	}
	cloned := make(map[string]any, len(toolInput))
	for k, v := range toolInput {
		cloned[k] = v
	}
	cloned["command"] = updatedCommand
	out := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":      "PreToolUse",
			"permissionDecision": "allow",
			"updatedInput":       cloned,
		},
	}
	b, err := json.Marshal(out)
	if err != nil {
		return FormatClaudePreToolUseOutput(allowDecision(), updatedCommand)
	}
	return append(b, '\n')
}

func findWorktreeEnvFile(grant *WorktreeGrant, workdir string) string {
	if grant != nil && strings.TrimSpace(grant.WorktreeRoot) != "" {
		candidate := filepath.Join(grant.WorktreeRoot, envBSQFile)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	dir := strings.TrimSpace(workdir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for {
		candidate := filepath.Join(dir, envBSQFile)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func readWorktreeEnvFile(path string) map[string]string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	vars := make(map[string]string)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '\'' && v[len(v)-1] == '\'') || (v[0] == '"' && v[len(v)-1] == '"')) {
			v = v[1 : len(v)-1]
			v = strings.ReplaceAll(v, `'\''`, `'`)
		}
		if k != "" && v != "" {
			vars[k] = v
		}
	}
	return vars
}

func collectBSQEnvVars(workdir string, env func(string) string) map[string]string {
	vars := make(map[string]string)
	if envPath := findWorktreeEnvFile(nil, workdir); envPath != "" {
		for k, v := range readWorktreeEnvFile(envPath) {
			vars[k] = v
		}
	}
	for _, k := range []string{
		"BSQ_PORT_BASE",
		"BSQ_PORT_STRIDE",
		"BSQ_PORT_SLOT",
		"BSQ_WORKTREE_SLOT",
		"BSQ_PORT_HTTP",
		"BSQ_PORT_MCP",
		"BSQ_PORT_METRICS",
		"BSQ_SCRATCH_DIR",
		"BSQ_RUN_ID",
		"BSQ_WORKTREE_ROOT",
	} {
		if v := strings.TrimSpace(env(k)); v != "" {
			vars[k] = v
		}
	}
	return vars
}

func writeClaudeEnvFile(envFilePath string, vars map[string]string) error {
	if strings.TrimSpace(envFilePath) == "" || len(vars) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(envFilePath), 0o755); err != nil {
		return err
	}
	content := FormatClaudeEnvExports(vars)
	f, err := os.OpenFile(envFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := io.WriteString(f, content)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func readAndConsumeResetBriefing(env func(string) string, workdir string) string {
	path := LookupEnv(env, "BSQ_RESET_BRIEFING")
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	maxBytes := ResolveInt64Config(0, workdir, EnvResetBriefingMaxBytes, DefaultResetBriefingMaxBytes, env)
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		data = data[:maxBytes]
	}
	_ = os.Rename(path, path+".injected")
	return strings.TrimSpace(string(data))
}

func formatPortAdvertisement(vars map[string]string) string {
	base := vars["BSQ_PORT_BASE"]
	scratch := vars["BSQ_SCRATCH_DIR"]
	if base == "" && scratch == "" {
		return ""
	}
	var parts []string
	if base != "" {
		if stride := vars["BSQ_PORT_STRIDE"]; stride != "" {
			parts = append(parts, fmt.Sprintf("BSQ_PORT_BASE=%s (stride %s)", base, stride))
		} else {
			parts = append(parts, fmt.Sprintf("BSQ_PORT_BASE=%s", base))
		}
	}
	if scratch != "" {
		parts = append(parts, fmt.Sprintf("BSQ_SCRATCH_DIR=%s", scratch))
	}
	return "Worktree runtime isolation: " + strings.Join(parts, ", ") + "."
}

func isIdlePromptPayload(event string, p hookPayload) bool {
	if strings.EqualFold(strings.TrimSpace(event), "idle_prompt") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(p.NotificationType), "idle_prompt") ||
		strings.EqualFold(strings.TrimSpace(p.NotificationTypeCamel), "idle_prompt") ||
		strings.EqualFold(strings.TrimSpace(p.Type), "idle_prompt")
}

func isOrchestratorLikeRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "orchestrator", RoleCoS, "chief", RolePM:
		return true
	default:
		return false
	}
}

func detectSwarmWorkerRole(p hookPayload, workdir string, env func(string) string, now time.Time) (string, bool) {
	if agentRole := strings.ToLower(LookupEnv(env, "BSQ_AGENT_ROLE")); agentRole != "" {
		if isOrchestratorLikeRole(agentRole) {
			return "", false
		}
		return agentRole, true
	}

	keyPath := ResolveGrantKeyPath("", workdir, env)
	key, _ := os.ReadFile(keyPath)
	res := ResolveEffectiveRole(p.Cwd, p.WorkspacePaths, env, key, now)
	if res.Grant != nil {
		gr := strings.ToLower(strings.TrimSpace(res.Grant.Role))
		if gr != "" && !isOrchestratorLikeRole(gr) {
			return gr, true
		}
	} else if grantPath, ok := FindWorktreeGrant(workdir); ok {
		if raw, err := os.ReadFile(grantPath); err == nil {
			var g WorktreeGrant
			if json.Unmarshal(raw, &g) == nil {
				gr := strings.ToLower(strings.TrimSpace(g.Role))
				if gr != "" && !isOrchestratorLikeRole(gr) {
					return gr, true
				}
			}
		}
	}

	if strings.TrimSpace(p.AgentID) != "" {
		at := strings.ToLower(strings.TrimSpace(p.AgentType))
		if at != "" && !isOrchestratorLikeRole(at) {
			return at, true
		}
		return RoleBuilder, true
	}

	if strings.TrimSpace(p.WorktreePath) != "" {
		at := strings.ToLower(strings.TrimSpace(p.AgentType))
		if at != "" && !isOrchestratorLikeRole(at) {
			return at, true
		}
		return RoleBuilder, true
	}

	trPath := strings.TrimSpace(p.TranscriptPath)
	if trPath == "" {
		trPath = strings.TrimSpace(p.TranscriptPathSnake)
	}
	if trPath != "" {
		slashed := filepath.ToSlash(trPath)
		if strings.Contains(slashed, "/subagents/") || strings.Contains(slashed, "/swarm-") {
			return RoleBuilder, true
		}
		if f, err := os.Open(trPath); err == nil {
			buf := make([]byte, 8192)
			n, _ := f.Read(buf)
			_ = f.Close()
			head := string(buf[:n])
			if strings.Contains(head, "<swarm_worker>") || strings.Contains(head, "You are a /swarm worker") {
				return RoleBuilder, true
			}
		}
	}

	explicitCwd := strings.TrimSpace(p.Cwd)
	if explicitCwd == "" && len(p.WorkspacePaths) > 0 {
		explicitCwd = strings.TrimSpace(p.WorkspacePaths[0])
	}
	if explicitCwd != "" {
		slashed := filepath.ToSlash(explicitCwd)
		if strings.Contains(slashed, "/.claude/worktrees/") || strings.Contains(slashed, "/swarm-") {
			return RoleBuilder, true
		}
	}

	return "", false
}

func formatSessionStartMessage(staticParts, dynamicParts []string, includeDynamicSep bool) string {
	staticText := joinNonEmpty("\n\n", staticParts...)
	dynamicText := joinNonEmpty("\n\n", dynamicParts...)
	if dynamicText == "" {
		return staticText
	}
	if !includeDynamicSep {
		return joinNonEmpty("\n\n", staticText, dynamicText)
	}
	if staticText == "" {
		return "--- dynamic session state ---\n\n" + dynamicText
	}
	return staticText + "\n\n--- dynamic session state ---\n\n" + dynamicText
}

func runSessionStartHookWithDeps(p hookPayload, out io.Writer, env func(string) string, deps hookDeps) {
	workdir := resolveHookWorkdir(p, deps.workdir)
	envVars := collectBSQEnvVars(workdir, env)
	if claudeEnvFile := strings.TrimSpace(env("CLAUDE_ENV_FILE")); claudeEnvFile != "" && len(envVars) > 0 {
		_ = writeClaudeEnvFile(claudeEnvFile, envVars)
	}
	resetBriefing := readAndConsumeResetBriefing(env, workdir)
	portAd := formatPortAdvertisement(envVars)

	now := time.Now()
	if deps.now != nil {
		now = deps.now()
	}
	role := LookupEnv(env, "BSQ_ROLE")
	workerRole, isWorker := detectSwarmWorkerRole(p, workdir, env, now)
	effectiveRole := role
	if isWorker {
		effectiveRole = workerRole
	}

	var acornOverlay string
	if acornName := ResolveAcorn("", workdir, env); acornName != "" {
		if ac, acErr := LoadActiveAcorn(acornName, workdir, "", env); acErr != nil {
			acornOverlay = fmt.Sprintf("Warning: Acorn cartridge %q load failed: %v", acornName, acErr)
		} else {
			acornOverlay = FormatAcornPersonaOverlay(ac, effectiveRole)
		}
	}
	lspHint := ""
	if LookupEnv(env, "BSQ_SESSION") != "" && effectiveRole != "" {
		lspHint = formatLSPAvailabilityHint("")
	}
	if isWorker || (role != "orchestrator" && role != "pm") {
		var repomapPrefix string
		if effectiveRole != "" {
			repomapPrefix = buildSessionStartRepomapPrefix(workdir, env)
		}
		if repomapPrefix != "" {
			// repomapPrefix already embeds Navigation (bsq lsp-first) guidance.
			lspHint = ""
		}
		includeSep := acornOverlay != ""
		if extra := formatSessionStartMessage([]string{repomapPrefix, acornOverlay, lspHint}, []string{portAd, resetBriefing}, includeSep); extra != "" {
			resp := map[string]any{
				"injectSteps": []map[string]any{
					{
						"systemMessage": map[string]string{
							"systemMessage": extra,
						},
					},
				},
			}
			enc, _ := json.Marshal(resp)
			_, _ = fmt.Fprintln(out, string(enc))
			return
		}
		_, _ = fmt.Fprintln(out, "{}")
		return
	}
	session := ResolveSessionEnv(env)
	if session == "" {
		session = "BorderSquirrel"
	}
	if role == "pm" {
		project := LookupEnv(env, "BSQ_PROJECT")
		if project == "" {
			project = "default"
		}
		stewardship := "Event-driven auto-wake + mechanical safety-net sweep (`bsq fleet dash` / `bsq watch`) wake idle/waiting sessions on high-signal Fleet Board posts (`[done]`, `[escalate]`, `[approval]`, `[blocked]`, `[dispatch]`) with zero-clobber on active turns and no wake on routine `[status]` — do NOT start a 10–15m `schedule` polling loop. Use `bsq fleet send --direct` only for manual emergency overrides, and ask the human before dispatching the next Milestone/wave (distinct from GitHub issue tracking, which is always autonomous)."
		if ResolveYOLOEnv(env) {
			stewardship = "YOLO MODE ACTIVE (BSQ_YOLO=1): Event-driven auto-wake + mechanical safety-net sweep (`bsq fleet dash` / `bsq watch`) wake idle/waiting sessions on high-signal Fleet Board posts (`[done]`, `[escalate]`, `[approval]`, `[blocked]`, `[dispatch]`) — do NOT start a 10–15m `schedule` polling loop. Use `bsq fleet send --direct` only for manual emergency overrides, and auto-chain unblocked dependency waves within the approved roadmap (respecting any explicitly parked issues/milestones)."
		}
		msg := fmt.Sprintf(
			"BSQ_ROLE=pm is ACTIVE (session: %s, project: %s). "+
				"You are the Pure Project Manager (PM) — obey ~/.gemini/config/rules/bsq-pm.md strictly: "+
				"NEVER write or edit repository files, NEVER run builds or test suites, and NEVER spawn `cto`, builders, `qa-builder`, or any `/swarm` workers (`swarm add` is strictly forbidden). "+
				"Per-Repo Issue Sovereignty: every repository owns its own GitHub Issues and Milestones — ALWAYS create, update, label (`gh label`), milestone (`gh api` on `repos/<owner>/<repo>/milestones`), comment on, and close issues inside the repository they belong to (`gh issue ... -R <owner>/<repo>`, labels `roadmap`, `P0`/`P1`/`P2`, `mod:<repo>`, `ready`/`dispatched`/`blocked`) without asking the human. "+
				"HARD PRIVACY GUARDRAIL: NEVER store private-repo roadmap items, private architecture details, or personal hostnames/paths in a public repository's issues or milestones. "+
				"Coordinate horizontally across project sessions via `bsq fleet status`, `bsq fleet dash`, `bsq fleet send <session> <message>`, `bsq fleet read --unread --mark-read`, and `bsq fleet retro --project $BSQ_PROJECT`. "+
				"%s",
			session, project, stewardship,
		)
		visWarn := pmMixedVisibilityHookWarning(project, env, deps)
		_, unread := readUnreadFleetHookMessagesWithDeps(env, deps)
		fullMsg := formatSessionStartMessage([]string{msg, acornOverlay}, []string{visWarn, unread, portAd, resetBriefing}, true)
		resp := map[string]any{
			"injectSteps": []map[string]any{
				{
					"systemMessage": map[string]string{
						"systemMessage": fullMsg,
					},
				},
			},
		}
		enc, _ := json.Marshal(resp)
		_, _ = fmt.Fprintln(out, string(enc))
		return
	}
	ctoModel := LookupEnv(env, "BSQ_CTO_MODEL")
	if ctoModel == "" {
		ctoModel = "gemini-4-neon-high"
	}
	workerModel := LookupEnv(env, "BSQ_WORKER_MODEL")
	if workerModel == "" {
		workerModel = "gemini-4-hydrogen-medium"
	}
	mergePolicy := strings.ToLower(LookupEnv(env, "BSQ_MERGE_POLICY"))
	if mergePolicy == "" {
		mergePolicy = string(MergePolicyAuto)
	}
	yolo := ResolveYOLOEnv(env)
	var policyGuidance string
	if yolo {
		mergePolicy = "yolo"
		policyGuidance = "YOLO MODE ACTIVE (BSQ_YOLO=1): Keep the CoS → CTO → Builders hierarchy (never edit repo files or run builds/tests as CoS) and keep isolated workspace: \"share\" worktrees, feature branches, and `gh pr create` PRs. " +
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

	project := LookupEnv(env, "BSQ_PROJECT")
	projectHeader := ""
	projectDirective := ""
	if project != "" {
		projectHeader = fmt.Sprintf(", project: %s", project)
		pmTarget := PMSessionName(project)
		projectDirective = fmt.Sprintf(
			" Project PM reporting is ACTIVE: report `[done]`, `[blocked]`/`[escalate]`, and periodic `[status]` updates back to `%s` via `bsq fleet send --project %s %s \"<message>\"` (posts to the shared Fleet Board without clobbering prompts; never finish PM-dispatched tasks silently).",
			pmTarget, project, pmTarget,
		)
	}

	maxBuilders := ResolveMaxParallelBuilders(0, workdir, yolo, env)
	builderCapDirective := fmt.Sprintf(" Max parallel builders (%s): %d.", EnvMaxParallelBuilders, maxBuilders)

	msg := fmt.Sprintf(
		"BSQ_ROLE=orchestrator is ACTIVE (session: %s%s, CTO model: %s, Builder model: %s). "+
			"Merge policy: %s — %s "+
			"If you are a /swarm worker (cto or builder), ignore this message. "+
			"Otherwise, you ARE the interactive BorderSquirrel Chief of Staff (CoS): obey ~/.gemini/config/rules/bsq-cos.md strictly — "+
			"NEVER edit repository files or run builds/tests yourself; delegate ALL engineering work to a persistent `cto` /swarm worker via `swarm` (action: \"add\", name: \"cto\", model: %q).%s%s",
		session, projectHeader, ctoModel, workerModel, mergePolicy, policyGuidance, ctoModel, builderCapDirective, projectDirective,
	)
	msgs, unread := readUnreadFleetHookMessagesWithDeps(env, deps)
	dispatchSeq := latestIncomingDispatchSeq(msgs, ResolveSessionEnv(env))
	ctoNotice, cosNotice := checkContextNoticesWithDeps(p, env, deps, dispatchSeq)
	repomapPrefix := buildSessionStartRepomapPrefix(workdir, env)
	fullMsg := formatSessionStartMessage(
		[]string{repomapPrefix, msg, acornOverlay},
		[]string{portAd, unread, ctoNotice, cosNotice, resetBriefing},
		true,
	)
	resp := map[string]any{
		"injectSteps": []map[string]any{
			{
				"systemMessage": map[string]string{
					"systemMessage": fullMsg,
				},
			},
		},
	}
	enc, _ := json.Marshal(resp)
	_, _ = fmt.Fprintln(out, string(enc))
}

func runEnvSyncHookWithDeps(p hookPayload, out io.Writer, env func(string) string, deps hookDeps) {
	workdir := resolveHookWorkdir(p, deps.workdir)
	if claudeEnvFile := strings.TrimSpace(env("CLAUDE_ENV_FILE")); claudeEnvFile != "" {
		vars := collectBSQEnvVars(workdir, env)
		if len(vars) > 0 {
			_ = writeClaudeEnvFile(claudeEnvFile, vars)
		}
	}
	_, _ = fmt.Fprintln(out, "{}")
}

func runSubagentStartHookWithDeps(p hookPayload, out io.Writer, env func(string) string, deps hookDeps) {
	// Per Amendment 1.1: SubagentStart must NEVER write $CLAUDE_ENV_FILE.
	workdir := resolveHookWorkdir(p, deps.workdir)
	vars := collectBSQEnvVars(workdir, env)

	var parts []string
	if ad := formatPortAdvertisement(vars); ad != "" {
		parts = append(parts, ad)
	}
	keyPath := ResolveGrantKeyPath("", workdir, env)
	key, _ := os.ReadFile(keyPath)
	now := time.Now()
	if deps.now != nil {
		now = deps.now()
	}
	res := ResolveEffectiveRole(p.Cwd, p.WorkspacePaths, env, key, now)
	if res.Grant != nil {
		grantCtx := fmt.Sprintf("Active worktree grant: role=%s task=%s root=%s", res.Grant.Role, res.Grant.TaskID, res.Grant.WorktreeRoot)
		if len(res.Grant.AllowedGlobs) > 0 {
			grantCtx += fmt.Sprintf(" allowed_globs=[%s]", strings.Join(res.Grant.AllowedGlobs, ", "))
		}
		parts = append(parts, grantCtx)
	}
	subagentRole := LookupEnv(env, "BSQ_ROLE")
	if len(parts) > 0 || subagentRole != "" || LookupEnv(env, "BSQ_SESSION") != "" {
		if subagentRole != "pm" {
			if repomapPrefix := buildSessionStartRepomapPrefix(workdir, env); repomapPrefix != "" {
				parts = append([]string{repomapPrefix}, parts...)
			}
		}
		if lspHint := formatLSPAvailabilityHint(""); lspHint != "" {
			parts = append(parts, lspHint)
		}
	}
	if len(parts) == 0 {
		return
	}
	resp := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "SubagentStart",
			"additionalContext": strings.Join(parts, "\n"),
		},
	}
	enc, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintln(out, string(enc))
}

func formatLSPAvailabilityHint(workdir string) string {
	statuses := lsp.DetectAll(workdir)
	var installed []string
	for _, s := range statuses {
		if s.Installed {
			installed = append(installed, s.Name)
		}
	}
	if len(installed) == 0 {
		return ""
	}
	return fmt.Sprintf("LSP code navigation available (%s): prefer `bsq lsp def|refs|hover <file>:<line>:<col>` and `bsq lsp syms <query>` over broad grep loops.", strings.Join(installed, ", "))
}

func appendHookLedgerEventBestEffort(workdir string, evType ledger.EventType, session, taskID string, payload any) {
	if strings.TrimSpace(workdir) == "" {
		return
	}
	ledgerDir := ResolveLedgerDir(workdir)
	if info, err := os.Stat(ledgerDir); err != nil || !info.IsDir() {
		if session == "" {
			return
		}
		if err := os.MkdirAll(ledgerDir, 0o755); err != nil {
			return
		}
	}
	store, _, err := ledger.Open(ledger.Options{Dir: ledgerDir})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		rawPayload = []byte("{}")
	}
	_, _ = store.Append(ledger.Envelope{
		Type:    evType,
		Session: session,
		TaskID:  taskID,
		Payload: rawPayload,
	})
}

func runWorktreeCreateHookWithDeps(p hookPayload, out io.Writer, env func(string) string, deps hookDeps) {
	// Per Amendment 1.1: WorktreeCreate must NEVER write $CLAUDE_ENV_FILE and must
	// print ONLY the raw absolute worktree path to stdout.
	workdir := resolveHookWorkdir(p, deps.workdir)
	if workdir == "" {
		return
	}
	wtName := strings.TrimSpace(p.Name)
	if wtName == "" {
		wtName = strings.TrimSpace(p.ToolUseID)
	}
	if wtName == "" {
		wtName = fmt.Sprintf("wt-%d", time.Now().Unix())
	}
	wtPath := strings.TrimSpace(p.WorktreePath)
	if wtPath == "" {
		wtPath = filepath.Join(workdir, ".claude", "worktrees", wtName)
	}
	if _, err := os.Stat(wtPath); os.IsNotExist(err) {
		_ = os.MkdirAll(filepath.Dir(wtPath), 0o755)
		branch := "worktree/" + wtName
		cmd := exec.Command("git", "-C", workdir, "worktree", "add", wtPath, "-b", branch)
		if outBytes, err := cmd.CombinedOutput(); err != nil {
			// Fallback if branch already exists: attach existing branch or detached HEAD.
			cmd2 := exec.Command("git", "-C", workdir, "worktree", "add", wtPath, branch)
			if _, err2 := cmd2.CombinedOutput(); err2 != nil {
				_ = outBytes
				return
			}
		}
	}

	canonicalWt := wtPath
	if resolved, err := filepath.EvalSymlinks(wtPath); err == nil {
		canonicalWt = resolved
	} else if abs, err := filepath.Abs(wtPath); err == nil {
		canonicalWt = abs
	}

	session := ResolveSessionEnv(env)
	leaseOpts := PortLeaseOptions{
		Session:      session,
		WorktreePath: canonicalWt,
		PID:          os.Getpid(),
		Getenv:       env,
	}
	envMap := map[string]string{
		"BSQ_WORKTREE_ROOT": canonicalWt,
	}
	if runID := LookupEnv(env, "BSQ_RUN_ID"); runID != "" {
		envMap["BSQ_RUN_ID"] = runID
	}
	if lease, err := AcquirePortLease(leaseOpts); err == nil {
		for k, v := range PortLeaseEnvMap(lease, leaseOpts.scratchRoot()) {
			envMap[k] = v
		}
	}
	_, _ = WriteWorktreeEnvFile(canonicalWt, envMap)

	keyPath := ResolveGrantKeyPath("", workdir, env)
	if key, err := os.ReadFile(keyPath); err == nil && len(key) > 0 {
		now := time.Now().UTC()
		if deps.now != nil {
			now = deps.now().UTC()
		}
		runID := envMap["BSQ_RUN_ID"]
		if runID == "" {
			runID = wtName
		}
		grantSession := session
		if grantSession == "" {
			grantSession = "bsq"
		}
		agentID := strings.TrimSpace(p.AgentID)
		if agentID == "" {
			agentID = wtName
		}
		_, _ = WriteWorktreeGrant(canonicalWt, WorktreeGrant{
			Version:      WorktreeGrantVersion,
			RunID:        runID,
			Session:      grantSession,
			Role:         RoleBuilder,
			TaskID:       wtName,
			AgentID:      agentID,
			WorktreeRoot: canonicalWt,
			AllowedGlobs: []string{"**"},
			IssuedAt:     now.Format(time.RFC3339),
			ExpiresAt:    now.Add(24 * time.Hour).Format(time.RFC3339),
		}, key)
	}

	appendHookLedgerEventBestEffort(workdir, ledger.EventWorktreeCreated, session, wtName, map[string]string{
		"worktree_path": canonicalWt,
		"name":          wtName,
	})

	_, _ = fmt.Fprintln(out, canonicalWt)
}

func runWorktreeRemoveHookWithDeps(p hookPayload, out io.Writer, env func(string) string, deps hookDeps) {
	wtPath := strings.TrimSpace(p.WorktreePath)
	if wtPath == "" {
		wtPath = strings.TrimSpace(p.Cwd)
	}
	if wtPath == "" && strings.TrimSpace(p.Name) != "" {
		if wd := resolveHookWorkdir(p, deps.workdir); wd != "" {
			wtPath = filepath.Join(wd, ".claude", "worktrees", strings.TrimSpace(p.Name))
		}
	}
	if wtPath != "" {
		if resolved, err := filepath.EvalSymlinks(wtPath); err == nil {
			wtPath = resolved
		}
		wtPath = filepath.Clean(wtPath)
		opts := PortLeaseOptions{Getenv: env}
		if leases, err := ListPortLeases(opts); err == nil {
			for _, l := range leases {
				lp := l.WorktreePath
				if resolved, err := filepath.EvalSymlinks(lp); err == nil {
					lp = resolved
				}
				if filepath.Clean(lp) == wtPath {
					_, _ = ReapAndReleaseLease(opts, l, nil)
					break
				}
			}
		}
	}
	_, _ = fmt.Fprintln(out, "{}")
}

func runStopFailureHookWithDeps(p hookPayload, out io.Writer, ttyPath string, env func(string) string, deps hookDeps) {
	emitOSC7501Status(ttyPath, "error", env)
	mirrorBlinktOrchestratorState("error", env)

	workdir := resolveHookWorkdir(p, deps.workdir)
	session := ResolveSessionEnv(env)
	if workdir != "" && (session != "" || func() bool {
		info, err := os.Stat(filepath.Join(workdir, ".bsq"))
		return err == nil && info.IsDir()
	}()) {
		appendHookLedgerEventBestEffort(workdir, ledger.EventEscalationOpened, session, "", map[string]string{
			"source":             "stop-failure",
			"error":              strings.TrimSpace(p.Error),
			"termination_reason": strings.TrimSpace(p.TerminationReason),
		})
	}
	_, _ = fmt.Fprintln(out, "{}")
}

func runTeammateIdleHookWithDeps(p hookPayload, out io.Writer, ttyPath string, env func(string) string, deps hookDeps) {
	emitOSC7501Status(ttyPath, "idle", env)

	hooksDir := deps.hooksDir
	if hooksDir == "" {
		hooksDir, _ = HookStateDir(env)
	}
	if hooksDir != "" {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = strings.TrimSpace(p.AgentID)
		}
		if name == "" {
			name = "teammate"
		}
		name = strings.ReplaceAll(name, string(filepath.Separator), "_")
		now := time.Now().UTC()
		if deps.now != nil {
			now = deps.now().UTC()
		}
		_ = writeHookStateAtomic(filepath.Join(hooksDir, "teammate-"+name+".json"), map[string]any{
			"name":    name,
			"state":   "idle",
			"idle_at": now.Format(time.RFC3339),
		})
	}
	_, _ = fmt.Fprintln(out, "{}")
}

// SanitiseTrailerValue strips CR, LF, and all ASCII control characters (< 0x20 and 0x7f).
func SanitiseTrailerValue(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			continue
		}
		b.WriteByte(c)
	}
	return strings.TrimSpace(b.String())
}

// RunPrepareCommitMsgHook injects deterministic FlightDeck trailers into commitMsgFile
// from the active signed WorktreeGrant, skipping merge and squash commits.
func RunPrepareCommitMsgHook(commitMsgFile, commitSource, sha, cwd string, env func(string) string) error {
	if env == nil {
		env = os.Getenv
	}
	if strings.TrimSpace(commitMsgFile) == "" {
		return errors.New("empty commit message file path")
	}
	if commitSource == "merge" || commitSource == "squash" {
		return nil
	}
	workdir := strings.TrimSpace(cwd)
	if workdir == "" {
		if abs, err := filepath.Abs(commitMsgFile); err == nil {
			workdir = filepath.Dir(abs)
			// If commitMsgFile is inside .git/COMMIT_EDITMSG, step out of .git.
			if filepath.Base(workdir) == ".git" {
				workdir = filepath.Dir(workdir)
			} else if strings.Contains(workdir, string(filepath.Separator)+".git"+string(filepath.Separator)) {
				idx := strings.Index(workdir, string(filepath.Separator)+".git"+string(filepath.Separator))
				if idx > 0 {
					workdir = workdir[:idx]
				}
			}
		}
	}
	if workdir == "" {
		workdir, _ = os.Getwd()
	}

	keyPath := ResolveGrantKeyPath("", workdir, env)
	key, err := os.ReadFile(keyPath)
	if err != nil || len(key) == 0 {
		return nil
	}
	res := ResolveEffectiveRole(workdir, nil, env, key, time.Now())
	if res.Grant == nil {
		return nil
	}

	trailers := []struct {
		key string
		val string
	}{
		{"BSQ-Run", SanitiseTrailerValue(res.Grant.RunID)},
		{"BSQ-Role", SanitiseTrailerValue(res.Grant.Role)},
		{"BSQ-Task", SanitiseTrailerValue(res.Grant.TaskID)},
		{"BSQ-Critic", SanitiseTrailerValue(res.Grant.CriticID)},
	}
	existingMsg, _ := os.ReadFile(commitMsgFile)
	existingStr := string(existingMsg)
	var trailerArgs []string
	added := 0
	for _, tr := range trailers {
		if tr.val == "" {
			continue
		}
		suffix := strings.TrimPrefix(tr.key, "BSQ-")
		if strings.Contains(existingStr, "BSQ-"+suffix+":") || strings.Contains(existingStr, "FlightDeck-"+suffix+":") {
			continue
		}
		trailerArgs = append(trailerArgs, "--trailer", tr.key+": "+tr.val)
		added++
	}
	if added == 0 {
		return nil
	}
	gitArgs := append([]string{"-C", workdir, "interpret-trailers", "--in-place"}, trailerArgs...)
	gitArgs = append(gitArgs, commitMsgFile)
	cmd := exec.Command("git", gitArgs...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git interpret-trailers: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// InstallPrepareCommitMsgHook installs FlightDeck's prepare-commit-msg wrapper
// in repoRoot without clobbering existing core.hooksPath or .git/hooks hooks.
func InstallPrepareCommitMsgHook(repoRoot, selfBin string) error {
	if strings.TrimSpace(repoRoot) == "" {
		return errors.New("empty repoRoot")
	}
	hooksDir := filepath.Join(repoRoot, ".githooks")
	if out, err := exec.Command("git", "-C", repoRoot, "config", "--get", "core.hooksPath").Output(); err == nil {
		if configured := strings.TrimSpace(string(out)); configured != "" {
			if filepath.IsAbs(configured) {
				hooksDir = configured
			} else {
				hooksDir = filepath.Join(repoRoot, configured)
			}
		}
	}
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return err
	}
	target := filepath.Join(hooksDir, "prepare-commit-msg")
	if existing, err := os.ReadFile(target); err == nil {
		if !strings.Contains(string(existing), "hook prepare-commit-msg") {
			chainedPath := filepath.Join(hooksDir, "prepare-commit-msg.local")
			if err := os.Rename(target, chainedPath); err != nil {
				return fmt.Errorf("preserve existing prepare-commit-msg hook: %w", err)
			}
		}
	}
	binCmd := "bsq"
	if strings.TrimSpace(selfBin) != "" {
		binCmd = selfBin
	}
	script := fmt.Sprintf(`#!/bin/sh
# BorderSquirrel prepare-commit-msg hook: injects signed WorktreeGrant trailers
# and chains to any pre-existing prepare-commit-msg hook without clobbering.

case "$2" in
  merge|squash)
    exit 0
    ;;
esac

BSQ_BIN="${BSQ_BIN:-%s}"
if command -v "$BSQ_BIN" >/dev/null 2>&1; then
  "$BSQ_BIN" hook prepare-commit-msg "$1" "$2" "$3" || exit $?
fi

if [ -n "$BSQ_CHAINED_PREPARE_COMMIT_MSG" ] && [ -x "$BSQ_CHAINED_PREPARE_COMMIT_MSG" ]; then
  exec "$BSQ_CHAINED_PREPARE_COMMIT_MSG" "$1" "$2" "$3"
fi

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
if [ -x "$SCRIPT_DIR/prepare-commit-msg.local" ]; then
  exec "$SCRIPT_DIR/prepare-commit-msg.local" "$1" "$2" "$3"
fi

LOCAL_HOOK="$(git rev-parse --git-path hooks/prepare-commit-msg.local 2>/dev/null || true)"
if [ -n "$LOCAL_HOOK" ] && [ -x "$LOCAL_HOOK" ]; then
  exec "$LOCAL_HOOK" "$1" "$2" "$3"
fi

exit 0
`, binCmd)
	return os.WriteFile(target, []byte(script), 0o755)
}

func pmMixedVisibilityHookWarning(project string, env func(string) string, deps hookDeps) string {
	project = strings.TrimSpace(project)
	if project == "" || strings.EqualFold(project, "default") {
		return ""
	}
	workdir := strings.TrimSpace(deps.workdir)
	if workdir == "" {
		workdir = "."
	}
	configured := readConfiguredRepos(workdir, env)
	detect := deps.detectProjectRepos
	if detect == nil {
		detect = DetectProjectRepos
	}
	repos := detect(project, configured, FleetOptions{})
	if len(repos) < 2 {
		return ""
	}
	fetcher := deps.repoVisibilityFetcher
	if fetcher == nil {
		fetcher = DefaultRepoVisibilityFetcher(workdir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	report := CheckMixedRepoVisibility(ctx, repos, fetcher)
	return FormatMixedVisibilityWarning(project, report)
}
