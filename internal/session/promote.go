package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

// PromoteOptions configures `bsq promote`.
type PromoteOptions struct {
	Project, Session, Workdir, StateDir, HomeDir, SelfBin string
	YOLO                                                  bool
	Runner                                                UpRunner
	Getenv                                                func(string) string
}

// RunPromote converts a live standalone BS-<repo> (or legacy FD-<repo>) Chief of Staff session into a
// named tab inside BS-PM-<project>, persisting BSQ_PROJECT=<project> in <repo>/bsq.env,
// launching BS-PM-<project> if needed (inheriting YOLO), and transferring the live window via Rex
// `session.transfer_window` without restarting running agents.
func RunPromote(opts PromoteOptions) (string, error) {
	project := strings.TrimSpace(opts.Project)
	if project == "" {
		return "", errors.New("project name is required (--project <X>)")
	}
	if err := bsq.ValidateProjectName(project); err != nil {
		return "", err
	}

	getenv := bsq.ResolveGetenv(opts.Getenv)
	stateDir := resolveStateDir(opts.StateDir)
	workdir := resolveWorkdir(opts.Workdir)

	session := defaultStr(opts.Session, bsq.ResolveSessionEnv(getenv))
	if session == "" && workdir != "" {
		session = DeriveSessionName("", workdir, nil)
	}
	if session == "" {
		return "", errors.New("source session is required (--session, BSQ_SESSION, or current repo)")
	}
	if bsq.IsPMSessionName(session) {
		return "", fmt.Errorf("cannot promote PM session %q into a project", session)
	}

	metaMap := bsq.ReadSessionMetaDir(stateDir)
	meta, hasMeta := metaMap[session]
	if hasMeta {
		if strings.EqualFold(strings.TrimSpace(meta.Role), "pm") {
			return "", fmt.Errorf("cannot promote PM session %q into a project", session)
		}
		if strings.TrimSpace(meta.ParentSession) != "" {
			return "", fmt.Errorf("session %q is already a tab in %q", session, meta.ParentSession)
		}
		workdir = defaultStr(meta.Workspace, workdir)
	}
	if workdir == "" {
		return "", errors.New("working directory could not be determined for bsq.env")
	}
	absDir, err := filepath.Abs(workdir)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(absDir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("working directory does not exist: %s", absDir)
	}

	runner := opts.Runner
	if runner == nil {
		runner = &rexUpRunner{}
	}
	sessions, err := runner.ListSessions()
	if err != nil {
		return "", fmt.Errorf("list Rex sessions: %w", err)
	}
	if !hasRexSession(sessions, session) {
		return "", fmt.Errorf("source Rex session %q is not live", session)
	}

	srcView, err := runner.SessionView(session)
	if err != nil {
		return "", fmt.Errorf("inspect source session %q: %w", session, err)
	}
	if srcView.SessionID == "" {
		return "", fmt.Errorf("source session %q returned empty session_id", session)
	}
	if len(srcView.Windows) == 0 {
		return "", fmt.Errorf("source session %q has no windows to transfer", session)
	}
	if len(srcView.Windows) > 1 {
		return "", fmt.Errorf("source session %q has %d windows; expected a single-window CoS session", session, len(srcView.Windows))
	}
	srcWin := srcView.Windows[0]
	var orchBlockID string
	for _, layer := range srcWin.Layers {
		for _, blk := range layer.Blocks {
			if blk.Label == "fleet" || blk.Label == "issues" {
				return "", fmt.Errorf("cannot promote PM session %q into a project", session)
			}
			if blk.Label == "orchestrator" && blk.BlockID != "" && orchBlockID == "" {
				orchBlockID = blk.BlockID
			}
		}
	}

	if err := bsq.UpsertRepoEnvKey(absDir, "BSQ_PROJECT", project); err != nil {
		return "", fmt.Errorf("update bsq.env: %w", err)
	}
	yolo := (hasMeta && meta.Yolo) || opts.YOLO || bsq.ResolveYOLOEnv(getenv)
	backend, err := bsq.ResolveBackend(meta.Backend)
	if err != nil {
		return "", err
	}

	pmSession := ResolveActivePMSession(sessions, project)
	if !hasRexSession(sessions, pmSession) {
		if err := RunUp(UpOptions{
			Project: project, PM: true, Force: true, Workdir: absDir,
			Backend: backend, YOLO: yolo, SelfBin: opts.SelfBin,
			StateDir: stateDir, HomeDir: opts.HomeDir, Runner: runner, Getenv: getenv,
		}); err != nil {
			return "", fmt.Errorf("launch PM session %q: %w", pmSession, err)
		}
	}

	pmView, err := runner.SessionView(pmSession)
	if err != nil {
		return "", fmt.Errorf("inspect PM session %q: %w", pmSession, err)
	}
	if pmView.SessionID == "" {
		return "", fmt.Errorf("PM session %q returned empty session_id", pmSession)
	}

	if _, err := rexAPICallJSON(runner, session, "session.transfer_window", map[string]any{
		"session_id": srcView.SessionID, "window_id": srcWin.WindowID,
		"to_session_id": pmView.SessionID, "focus": true,
	}); err != nil {
		return "", fmt.Errorf("transfer window %s to %s: %w", srcWin.WindowID, pmSession, err)
	}

	windowName := deriveRepoWindowName(session)
	if _, err := rexAPICallJSON(runner, pmSession, "session.set_window_label", map[string]any{
		"session_id": pmView.SessionID, "window_id": srcWin.WindowID, "label": windowName,
	}); err != nil {
		return "", fmt.Errorf("set window label %q on %s: %w", windowName, pmSession, err)
	}
	if err := runner.KillSession(session); err != nil {
		return "", fmt.Errorf("clean up empty source session %q: %w", session, err)
	}

	if !hasMeta {
		meta = bsq.SessionMeta{Session: session, Role: "orchestrator", Workspace: absDir, Backend: string(backend), Yolo: yolo}
	}
	meta.Project, meta.ParentSession, meta.WindowID, meta.WindowName = project, pmSession, srcWin.WindowID, windowName
	meta.OrchestratorBlockID = defaultStr(orchBlockID, meta.OrchestratorBlockID)
	meta.UpdatedAt = time.Now().UTC()
	if err := bsq.WriteSessionMetaToDir(stateDir, meta); err != nil {
		return "", fmt.Errorf("update session metadata: %w", err)
	}
	return fmt.Sprintf("Promoted %q into PM session %q as tab %q (%s)", session, pmSession, windowName, srcWin.WindowID), nil
}
