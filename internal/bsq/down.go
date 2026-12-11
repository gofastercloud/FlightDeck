package bsq

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// DownTargetKind describes how a targeted BorderSquirrel Rex session or tab
// is shut down.
type DownTargetKind string

const (
	// DownTargetKillSession terminates an entire Rex session.
	DownTargetKillSession DownTargetKind = "kill_session"
	// DownTargetCloseWindow closes a single member CoS tab inside a host PM session.
	DownTargetCloseWindow DownTargetKind = "close_window"
)

// DownTarget describes a single Rex session or tab targeted by `bsq down`.
type DownTarget struct {
	Session       string         `json:"session"`
	ParentSession string         `json:"parent_session,omitempty"`
	WindowID      string         `json:"window_id,omitempty"`
	WindowName    string         `json:"window_name,omitempty"`
	Project       string         `json:"project,omitempty"`
	Role          string         `json:"role,omitempty"`
	Kind          DownTargetKind `json:"kind"`
	State         string         `json:"state,omitempty"`
	ActiveWorkers int            `json:"active_workers,omitempty"`
}

// DownOptions configures RunDown.
type DownOptions struct {
	Project        string
	Session        string
	DryRun         bool
	Force          bool
	Workdir        string
	StateDir       string
	PortStateDir   string
	ScratchRoot    string
	BrainDir       string
	ClaudeDir      string
	ProtectedPGIDs []int

	Getenv         func(string) string
	Runner         FleetRunner
	RexKill        func(session string) error
	RexCloseWindow func(hostSession, windowID string) error
	ReapLease      func(leaseOpts PortLeaseOptions, lease PortLease, protectedPGIDs []int) (ReapResult, error)
}

// DownResult summarises the planned or executed shutdown actions.
type DownResult struct {
	Mode              string       `json:"mode"` // "project" or "session"
	Project           string       `json:"project,omitempty"`
	Session           string       `json:"session,omitempty"`
	DryRun            bool         `json:"dry_run"`
	Force             bool         `json:"force,omitempty"`
	Targets           []DownTarget `json:"targets,omitempty"`
	StoppedSessions   []string     `json:"stopped_sessions,omitempty"`
	Leases            []PortLease  `json:"leases,omitempty"`
	ReapedLeases      []PortLease  `json:"reaped_leases,omitempty"`
	RemovedStateFiles []string     `json:"removed_state_files,omitempty"`
	ActiveWarnings    []string     `json:"active_warnings,omitempty"`
}

// RunDown resolves the target project or session, checks the active-worker
// guard, terminates the targeted Rex sessions/tabs, reaps matching ephemeral
// port leases, and removes transient per-session state files.
func RunDown(opts DownOptions) (DownResult, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	project := strings.TrimSpace(opts.Project)
	session := strings.TrimSpace(opts.Session)
	if project != "" && session != "" {
		return DownResult{}, errors.New("--project and --session are mutually exclusive")
	}

	res := DownResult{
		DryRun: opts.DryRun,
		Force:  opts.Force,
	}

	if project != "" {
		if err := ValidateProjectName(project); err != nil {
			return res, err
		}
		res.Mode = "project"
		res.Project = project
	} else {
		res.Mode = "session"
		if session == "" {
			session = ResolveSessionEnv(getenv)
		}
		if session == "" {
			workdir := strings.TrimSpace(opts.Workdir)
			if workdir == "" {
				workdir, _ = os.Getwd()
			}
			session = DeriveSessionName("", workdir, nil)
		}
		if err := validateDownSessionName(session); err != nil {
			return res, err
		}
		res.Session = session
	}

	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = SessionMetaDir()
	}
	baseStateDir := ResolveStateFile(getenv)
	if strings.TrimSpace(opts.StateDir) != "" {
		baseStateDir = filepath.Dir(stateDir)
	}
	portStateDir := strings.TrimSpace(opts.PortStateDir)
	if portStateDir == "" {
		portStateDir = baseStateDir
	}
	scratchRoot := strings.TrimSpace(opts.ScratchRoot)
	if scratchRoot == "" {
		scratchRoot = DefaultScratchRoot(getenv)
	}

	if _, err := os.ReadDir(stateDir); err != nil && !os.IsNotExist(err) {
		if isPermissionError(err) {
			return res, fmt.Errorf("read session state dir %q: %w", stateDir, err)
		}
	}
	metaMap := ReadSessionMetaDir(stateDir)

	report := DiscoverFleet(FleetOptions{
		LocalOnly: true,
		Runner:    opts.Runner,
		StateDir:  stateDir,
		BrainDir:  opts.BrainDir,
		ClaudeDir: opts.ClaudeDir,
	})
	for _, u := range report.UnreachableHosts {
		if u.Host == "local" && isPermissionErrorMsg(u.Error) {
			return res, fmt.Errorf("discover local rex sessions: %s", u.Error)
		}
	}

	associated := make(map[string]bool)
	var targets []DownTarget
	var activeWarnings []string

	if res.Mode == "project" {
		pmSession := PMSessionName(project)
		associated[pmSession] = true
		for _, m := range metaMap {
			if m.Project == project || m.Session == pmSession || m.ParentSession == pmSession {
				if m.Session != "" {
					associated[m.Session] = true
				}
			}
		}

		seenTargets := make(map[string]bool)
		hasPMTab := false
		for _, s := range report.Sessions {
			matches := s.Project == project || s.Session == pmSession || s.ParentSession == pmSession
			if !matches {
				continue
			}
			associated[s.Session] = true
			if w := formatActiveWorkerWarning(s); w != "" {
				activeWarnings = append(activeWarnings, w)
			}
			if s.ParentSession == pmSession {
				hasPMTab = true
				continue
			}
			if !seenTargets[s.Session] {
				seenTargets[s.Session] = true
				targets = append(targets, DownTarget{
					Session:       s.Session,
					Project:       s.Project,
					Role:          s.Role,
					Kind:          DownTargetKillSession,
					State:         s.State,
					ActiveWorkers: s.ActiveWorkers,
				})
			}
		}
		if hasPMTab && !seenTargets[pmSession] {
			seenTargets[pmSession] = true
			targets = append(targets, DownTarget{
				Session: pmSession,
				Project: project,
				Role:    "pm",
				Kind:    DownTargetKillSession,
			})
		}
	} else {
		associated[session] = true
		for _, m := range metaMap {
			if m.ParentSession == session && m.Session != "" {
				associated[m.Session] = true
			}
		}
		for _, s := range report.Sessions {
			if s.Session == session {
				if w := formatActiveWorkerWarning(s); w != "" {
					activeWarnings = append(activeWarnings, w)
				}
				if strings.TrimSpace(s.ParentSession) != "" {
					targets = append(targets, DownTarget{
						Session:       s.Session,
						ParentSession: s.ParentSession,
						WindowID:      s.WindowID,
						WindowName:    s.WindowName,
						Project:       s.Project,
						Role:          s.Role,
						Kind:          DownTargetCloseWindow,
						State:         s.State,
						ActiveWorkers: s.ActiveWorkers,
					})
				} else {
					targets = append(targets, DownTarget{
						Session:       s.Session,
						Project:       s.Project,
						Role:          s.Role,
						Kind:          DownTargetKillSession,
						State:         s.State,
						ActiveWorkers: s.ActiveWorkers,
					})
				}
				continue
			}
			if s.ParentSession == session {
				associated[s.Session] = true
				if w := formatActiveWorkerWarning(s); w != "" {
					activeWarnings = append(activeWarnings, w)
				}
			}
		}
	}

	sort.Slice(targets, func(i, j int) bool {
		return targets[i].Session < targets[j].Session
	})
	sort.Strings(activeWarnings)
	res.Targets = targets
	res.ActiveWarnings = activeWarnings

	if len(activeWarnings) > 0 && !opts.Force && !opts.DryRun {
		return res, fmt.Errorf("refusing to shut down active session(s): %s; pass --force to override", strings.Join(activeWarnings, "; "))
	}

	leaseOpts := PortLeaseOptions{
		StateDir:    portStateDir,
		ScratchRoot: scratchRoot,
		Getenv:      getenv,
	}
	leasesPath := filepath.Join(portStateDir, portLeasesFileName)
	if _, statErr := os.Stat(leasesPath); statErr != nil {
		if isPermissionError(statErr) {
			return res, fmt.Errorf("stat port leases %q: %w", leasesPath, statErr)
		}
		if !os.IsNotExist(statErr) {
			return res, fmt.Errorf("stat port leases %q: %w", leasesPath, statErr)
		}
	} else {
		leases, err := ListPortLeases(leaseOpts)
		if err != nil {
			return res, fmt.Errorf("list port leases: %w", err)
		}
		for _, l := range leases {
			if associated[strings.TrimSpace(l.Session)] {
				res.Leases = append(res.Leases, l)
			}
		}
	}

	if opts.DryRun {
		return res, nil
	}

	killSession := opts.RexKill
	if killSession == nil {
		killSession = defaultRexKillSession
	}
	closeWindow := opts.RexCloseWindow
	if closeWindow == nil {
		closeWindow = defaultRexCloseWindow
	}

	for _, t := range targets {
		switch t.Kind {
		case DownTargetCloseWindow:
			if strings.TrimSpace(t.WindowID) == "" {
				return res, fmt.Errorf("cannot close member tab %q in %q: missing window ID", t.Session, t.ParentSession)
			}
			if err := closeWindow(t.ParentSession, t.WindowID); err != nil {
				return res, fmt.Errorf("close window %s in %s: %w", t.WindowID, t.ParentSession, err)
			}
		default:
			if err := killSession(t.Session); err != nil {
				return res, fmt.Errorf("kill session %s: %w", t.Session, err)
			}
		}
		res.StoppedSessions = append(res.StoppedSessions, t.Session)
	}

	reaper := opts.ReapLease
	if reaper == nil {
		reaper = ReapAndReleaseLease
	}
	protectedPGIDs := make([]int, 0, 1+len(opts.ProtectedPGIDs))
	protectedPGIDs = append(protectedPGIDs, syscall.Getpgrp())
	protectedPGIDs = append(protectedPGIDs, opts.ProtectedPGIDs...)

	for _, lease := range res.Leases {
		if _, err := reaper(leaseOpts, lease, protectedPGIDs); err != nil {
			return res, fmt.Errorf("reap lease slot %d (%s): %w", lease.Slot, lease.Session, err)
		}
		res.ReapedLeases = append(res.ReapedLeases, lease)
	}

	sessionList := make([]string, 0, len(associated))
	for s := range associated {
		sessionList = append(sessionList, s)
	}
	sort.Strings(sessionList)

	for _, s := range sessionList {
		for _, p := range transientSessionStatePaths(stateDir, baseStateDir, s) {
			if err := os.Remove(p); err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return res, fmt.Errorf("remove transient state %q: %w", p, err)
			}
			res.RemovedStateFiles = append(res.RemovedStateFiles, p)
		}
	}

	return res, nil
}

// RenderDownSummary formats a concise human-readable summary of a RunDown result.
func RenderDownSummary(res DownResult) string {
	var b strings.Builder
	prefix := ""
	if res.DryRun {
		prefix = "[dry-run] "
	}

	if len(res.Targets) == 0 && len(res.Leases) == 0 && len(res.RemovedStateFiles) == 0 {
		if res.Mode == "project" {
			fmt.Fprintf(&b, "%sNo running sessions, leases, or transient state found for project %q.\n", prefix, res.Project)
		} else {
			fmt.Fprintf(&b, "%sNo running session, leases, or transient state found for %q.\n", prefix, res.Session)
		}
		return b.String()
	}

	if res.Mode == "project" {
		fmt.Fprintf(&b, "%sShutting down project %q:\n", prefix, res.Project)
	} else {
		fmt.Fprintf(&b, "%sShutting down session %q:\n", prefix, res.Session)
	}

	for _, t := range res.Targets {
		if t.Kind == DownTargetCloseWindow {
			fmt.Fprintf(&b, "  - close tab %s (window %s in %s)\n", t.Session, t.WindowID, t.ParentSession)
		} else {
			fmt.Fprintf(&b, "  - kill session %s\n", t.Session)
		}
	}
	for _, l := range res.Leases {
		fmt.Fprintf(&b, "  - reap lease slot %d (session=%s, ports=%d-%d, pgid=%d)\n",
			l.Slot, l.Session, l.BasePort, l.BasePort+l.Stride-1, l.PGID)
	}
	if !res.DryRun && len(res.RemovedStateFiles) > 0 {
		fmt.Fprintf(&b, "  - removed %d transient state file(s)\n", len(res.RemovedStateFiles))
	}
	if res.DryRun && len(res.ActiveWarnings) > 0 {
		fmt.Fprintf(&b, "  warning: active workers detected (%s); pass --force to shut down\n",
			strings.Join(res.ActiveWarnings, "; "))
	}
	return b.String()
}

func formatActiveWorkerWarning(s FleetSession) string {
	if s.State != "working" && s.ActiveWorkers <= 0 {
		return ""
	}
	if s.ActiveWorkers > 0 {
		return fmt.Sprintf("%s (%d active worker(s), state=%s)", s.Session, s.ActiveWorkers, s.State)
	}
	return fmt.Sprintf("%s (state=%s)", s.Session, s.State)
}

func validateDownSessionName(session string) error {
	s := strings.TrimSpace(session)
	if s == "" {
		return errors.New("session name is required")
	}
	if strings.ContainsAny(s, `/\`) || s == "." || s == ".." {
		return fmt.Errorf("invalid session name %q: must not contain path separators or traversal segments", session)
	}
	return nil
}

func transientSessionStatePaths(stateDir, baseStateDir, session string) []string {
	if validateDownSessionName(session) != nil {
		return nil
	}
	safe := SanitiseSessionName(session)
	var paths []string
	if stateDir != "" {
		paths = append(paths,
			filepath.Join(stateDir, session+".json"),
			filepath.Join(stateDir, session+".json.tmp"),
		)
	}
	if baseStateDir != "" {
		paths = append(paths,
			ClipSnippetPath(filepath.Join(baseStateDir, "snippets"), session),
			filepath.Join(baseStateDir, "hooks", safe+"-pm-report.json"),
			filepath.Join(baseStateDir, "hooks", safe+"-cto-ctx.json"),
			filepath.Join(baseStateDir, "hooks", safe+"-cos-ctx.json"),
		)
	}
	return paths
}

func defaultRexKillSession(session string) error {
	out, err := exec.Command("rex", "--autostart=false", "kill", session).CombinedOutput()
	if err != nil {
		return formatRexCmdErr(err, out)
	}
	return nil
}

func defaultRexCloseWindow(hostSession, windowID string) error {
	out, err := exec.Command("rex", "--autostart=false", "window", "close", "-s", hostSession, windowID).CombinedOutput()
	if err != nil {
		return formatRexCmdErr(err, out)
	}
	return nil
}

func isPermissionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return true
	}
	return isPermissionErrorMsg(err.Error())
}

func isPermissionErrorMsg(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "operation not permitted") || strings.Contains(lower, "permission denied")
}
