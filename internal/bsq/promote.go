package bsq

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PromoteOptions configures `flightdeck promote`.
type PromoteOptions struct {
	Project  string
	Session  string
	Workdir  string
	YOLO     bool
	StateDir string
	HomeDir  string
	SelfBin  string
	Runner   UpRunner
	Getenv   func(string) string
}

// RunPromote converts a live standalone BS-<repo> (or legacy FD-<repo>) Chief of Staff session into a
// named tab inside BS-PM-<project> (falling back to a live legacy FD-PM-<project> session if present),
// persisting FLIGHTDECK_PROJECT=<project> in <repo>/bsq.env (or existing legacy env file), launching BS-PM-<project> if needed
// (inheriting YOLO), and transferring the live window via Rex `session.transfer_window` without
// restarting running agents.
func RunPromote(opts PromoteOptions) (string, error) {
	project := strings.TrimSpace(opts.Project)
	if project == "" {
		return "", errors.New("project name is required (--project <X>)")
	}
	if err := ValidateProjectName(project); err != nil {
		return "", err
	}

	getenv := resolveGetenv(opts.Getenv)
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = SessionMetaDir()
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		if wd, err := os.Getwd(); err == nil {
			workdir = wd
		}
	}

	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = ResolveSessionEnv(getenv)
	}
	derivedFromWorkdir := false
	if session == "" && workdir != "" {
		session = DeriveSessionName("", workdir, nil)
		derivedFromWorkdir = true
	}
	if session == "" {
		return "", errors.New("source session is required (--session, FLIGHTDECK_SESSION, or current repo)")
	}
	if IsPMSessionName(session) {
		return "", fmt.Errorf("cannot promote PM session %q into a project", session)
	}

	metaMap := ReadSessionMetaDir(stateDir)
	meta, hasMeta := metaMap[session]
	if hasMeta {
		if strings.EqualFold(strings.TrimSpace(meta.Role), "pm") {
			return "", fmt.Errorf("cannot promote PM session %q into a project", session)
		}
		if strings.TrimSpace(meta.ParentSession) != "" {
			return "", fmt.Errorf("session %q is already a tab in %q", session, meta.ParentSession)
		}
		if strings.TrimSpace(meta.Workspace) != "" {
			workdir = meta.Workspace
		}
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
	if !hasRexSession(sessions, session) && derivedFromWorkdir {
		legacy := LegacySessionName(TrimManagedSessionPrefix(session))
		if hasRexSession(sessions, legacy) {
			session = legacy
			meta, hasMeta = metaMap[session]
			if hasMeta {
				if strings.EqualFold(strings.TrimSpace(meta.Role), "pm") {
					return "", fmt.Errorf("cannot promote PM session %q into a project", session)
				}
				if strings.TrimSpace(meta.ParentSession) != "" {
					return "", fmt.Errorf("session %q is already a tab in %q", session, meta.ParentSession)
				}
			}
		}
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

	if err := UpsertFlightdeckEnvKey(absDir, "FLIGHTDECK_PROJECT", project); err != nil {
		return "", fmt.Errorf("update bsq.env: %w", err)
	}

	yolo := (hasMeta && meta.Yolo) || opts.YOLO || ResolveYOLOEnv(getenv)
	backend, err := ResolveBackend(meta.Backend)
	if err != nil {
		return "", err
	}

	pmSession := ResolveActivePMSession(sessions, project)
	if !hasRexSession(sessions, pmSession) {
		if err := RunUp(UpOptions{
			Project:  project,
			PM:       true,
			Force:    true,
			Workdir:  absDir,
			Backend:  backend,
			YOLO:     yolo,
			SelfBin:  opts.SelfBin,
			StateDir: stateDir,
			HomeDir:  opts.HomeDir,
			Runner:   runner,
			Getenv:   getenv,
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

	transferPayload, err := json.Marshal(map[string]any{
		"session_id":    srcView.SessionID,
		"window_id":     srcWin.WindowID,
		"to_session_id": pmView.SessionID,
		"focus":         true,
	})
	if err != nil {
		return "", err
	}
	if _, err := runner.APICall(session, "session.transfer_window", transferPayload); err != nil {
		return "", fmt.Errorf("transfer window %s to %s: %w", srcWin.WindowID, pmSession, err)
	}

	windowName := deriveRepoWindowName(session)
	labelPayload, err := json.Marshal(map[string]any{
		"session_id": pmView.SessionID,
		"window_id":  srcWin.WindowID,
		"label":      windowName,
	})
	if err != nil {
		return "", err
	}
	if _, err := runner.APICall(pmSession, "session.set_window_label", labelPayload); err != nil {
		return "", fmt.Errorf("set window label %q on %s: %w", windowName, pmSession, err)
	}

	if err := runner.KillSession(session); err != nil {
		return "", fmt.Errorf("clean up empty source session %q: %w", session, err)
	}

	if !hasMeta {
		meta = SessionMeta{
			Session:   session,
			Role:      "orchestrator",
			Workspace: absDir,
			Backend:   string(backend),
			Yolo:      yolo,
		}
	}
	meta.Project = project
	meta.ParentSession = pmSession
	meta.WindowID = srcWin.WindowID
	meta.WindowName = windowName
	if orchBlockID != "" {
		meta.OrchestratorBlockID = orchBlockID
	}
	meta.UpdatedAt = time.Now().UTC()
	if err := writeSessionMetaToDir(stateDir, meta); err != nil {
		return "", fmt.Errorf("update session metadata: %w", err)
	}

	return fmt.Sprintf("Promoted %q into PM session %q as tab %q (%s)", session, pmSession, windowName, srcWin.WindowID), nil
}
