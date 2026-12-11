package bsq

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultFleetWakeDebounce suppresses rapid burst auto-wakes for the same
	// target session within this window.
	DefaultFleetWakeDebounce = 30 * time.Second

	// DefaultFleetRewakeCooldown prevents the mechanical safety-net sweep from
	// re-waking the exact same unread sequence on every tick, while still
	// self-healing if an earlier wake was genuinely dropped.
	DefaultFleetRewakeCooldown = 5 * time.Minute
)

var highSignalFleetMarkers = []string{
	"[done]",
	"[escalate]",
	"[approval]",
	"[blocked]",
	"[dispatch]",
}

type fleetWakeDebounceState struct {
	LastWakeAt time.Time `json:"last_wake_at"`
	LastSeq    int64     `json:"last_seq"`
}

// IsHighSignalFleetMessage reports whether text carries a leading high-signal
// Fleet Board marker ([done], [escalate], [approval], [blocked], or [dispatch],
// case-insensitive), optionally preceded by one or more @mention tokens.
// Routine [status] updates (even if their YAML body mentions done: or other
// markers) and unmarked text return false.
func IsHighSignalFleetMessage(text string) bool {
	s := strings.TrimSpace(text)
	for strings.HasPrefix(s, "@") {
		idx := strings.IndexAny(s, " \t\r\n")
		if idx < 0 {
			return false
		}
		s = strings.TrimSpace(s[idx:])
	}
	lower := strings.ToLower(s)
	for _, marker := range highSignalFleetMarkers {
		if strings.HasPrefix(lower, marker) {
			return true
		}
	}
	return false
}

// FormatFleetWakePrompt formats a concise wake-up prompt for an idle or waiting
// orchestrator pane referencing the Fleet Board message sequence and sender.
func FormatFleetWakePrompt(msg FleetBoardMessage) string {
	from := strings.TrimSpace(msg.From)
	if from == "" {
		from = "unknown"
	}
	if IsDispatchMessage(msg.Text) {
		return fmt.Sprintf("New Fleet Board dispatch (#%d) from %s — read and action it now.", msg.Seq, from)
	}
	return fmt.Sprintf("New Fleet Board message (#%d) from %s — read and action it now.", msg.Seq, from)
}

func fleetWakeDebouncePath(stateDir, project, session string) (string, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return "", errors.New("fleet wake debounce requires a non-empty project")
	}
	if err := ValidateProjectName(project); err != nil {
		return "", err
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return "", errors.New("fleet wake debounce requires a non-empty session")
	}
	if strings.Contains(session, "..") || strings.ContainsAny(session, "/\\") {
		return "", fmt.Errorf("invalid session name %q for wake debounce", session)
	}
	return filepath.Join(
		stateDir,
		"wake-debounce",
		SanitiseSessionName(project),
		SanitiseSessionName(session)+".json",
	), nil
}

// TryClaimFleetWake records an auto-wake attempt for (project, session) under
// stateDir/wake-debounce and returns false if a wake was already claimed within
// window.
func TryClaimFleetWake(stateDir, project, session string, seq int64, now time.Time, window time.Duration) (bool, error) {
	return tryClaimFleetWakeWithCooldown(stateDir, project, session, seq, now, window, 0)
}

func tryClaimFleetWakeWithCooldown(stateDir, project, session string, seq int64, now time.Time, debounceWindow, rewakeCooldown time.Duration) (bool, error) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		stateDir = StateRootDir(os.Getenv)
	}
	path, err := fleetWakeDebouncePath(stateDir, project, session)
	if err != nil {
		return false, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if debounceWindow <= 0 {
		debounceWindow = DefaultFleetWakeDebounce
	}

	raw, err := os.ReadFile(path)
	if err == nil {
		var prev fleetWakeDebounceState
		if jsonErr := json.Unmarshal(raw, &prev); jsonErr == nil && !prev.LastWakeAt.IsZero() {
			elapsed := now.Sub(prev.LastWakeAt)
			if elapsed < debounceWindow {
				return false, nil
			}
			if rewakeCooldown > 0 && seq > 0 && prev.LastSeq == seq && elapsed < rewakeCooldown {
				return false, nil
			}
		}
	} else if !os.IsNotExist(err) && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("read wake debounce state: %w", err)
	}

	if err := writeFleetWakeDebounceState(path, fleetWakeDebounceState{
		LastWakeAt: now.UTC(),
		LastSeq:    seq,
	}); err != nil {
		return false, err
	}
	return true, nil
}

func writeFleetWakeDebounceState(path string, state fleetWakeDebounceState) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create wake debounce directory: %w", err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("marshal wake debounce state: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".wake-*")
	if err != nil {
		return fmt.Errorf("create temp wake debounce file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write wake debounce file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close wake debounce file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename wake debounce file: %w", err)
	}
	return nil
}

// FleetWakeSweepOptions configures SweepUnreadHighSignalWakes.
type FleetWakeSweepOptions struct {
	Project        string
	LocalOnly      bool
	Report         *FleetReport
	Runner         FleetRunner
	StateDir       string
	BoardDir       string
	Getenv         func(string) string
	Now            func() time.Time
	DebounceWindow time.Duration
	RewakeCooldown time.Duration
}

// FleetWakeSweepResult summarises one deterministic mechanical wake sweep.
type FleetWakeSweepResult struct {
	Checked int
	Woken   int
	Skipped int
	Errors  []string
}

// SweepUnreadHighSignalWakes performs a deterministic, zero-LLM safety-net
// sweep across discovered sessions, waking idle or waiting sessions that have
// unread high-signal Fleet Board messages without clobbering active turns.
func SweepUnreadHighSignalWakes(opts FleetWakeSweepOptions) (FleetWakeSweepResult, error) {
	var result FleetWakeSweepResult

	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	runner := opts.Runner
	if runner == nil {
		runner = &rexFleetRunner{}
	}

	debounceWindow := opts.DebounceWindow
	if debounceWindow <= 0 {
		debounceWindow = DefaultFleetWakeDebounce
	}
	rewakeCooldown := opts.RewakeCooldown
	if rewakeCooldown <= 0 {
		rewakeCooldown = DefaultFleetRewakeCooldown
	}

	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = StateRootDir(getenv)
	}
	boardDir := strings.TrimSpace(opts.BoardDir)
	if boardDir == "" {
		if strings.TrimSpace(opts.StateDir) != "" {
			boardDir = filepath.Join(stateDir, "boards")
		} else {
			var err error
			boardDir, err = FleetBoardDir(getenv)
			if err != nil {
				return result, err
			}
		}
	}

	var report FleetReport
	if opts.Report != nil {
		report = *opts.Report
	} else {
		report = DiscoverFleet(FleetOptions{
			Project:   opts.Project,
			LocalOnly: opts.LocalOnly,
			Runner:    runner,
			StateDir:  opts.StateDir,
		})
	}
	if err := report.LocalError(); err != nil {
		return result, err
	}

	for _, s := range report.Sessions {
		sessionProject := strings.TrimSpace(s.Project)
		if sessionProject == "" {
			result.Skipped++
			continue
		}
		if opts.Project != "" && !strings.EqualFold(sessionProject, opts.Project) {
			result.Skipped++
			continue
		}
		if s.State != "idle" && s.State != "waiting" {
			result.Skipped++
			continue
		}

		workdir := "."
		if s.Host == "local" && strings.TrimSpace(s.Workspace) != "" {
			workdir = strings.TrimSpace(s.Workspace)
		}
		if !ResolveBoolConfig(nil, workdir, EnvFleetAutoWake, DefaultFleetAutoWake, getenv) {
			result.Skipped++
			continue
		}

		result.Checked++

		unread, err := readUnreadFleetMessagesInDir(boardDir, sessionProject, s.Session, false)
		if err != nil {
			if IsPermissionError(err) {
				return result, err
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}

		var latest FleetBoardMessage
		var found bool
		for _, m := range unread {
			if strings.EqualFold(strings.TrimSpace(m.From), s.Session) {
				continue
			}
			if IsHighSignalFleetMessage(m.Text) {
				latest = m
				found = true
			}
		}
		if !found {
			result.Skipped++
			continue
		}

		claimed, err := tryClaimFleetWakeWithCooldown(stateDir, sessionProject, s.Session, latest.Seq, now, debounceWindow, rewakeCooldown)
		if err != nil {
			if IsPermissionError(err) {
				return result, err
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		if !claimed {
			result.Skipped++
			continue
		}

		rexSession := s.RexSession()
		blockTarget := resolveOrchestratorBlockTarget(runner, s, rexSession)
		prompt := FormatFleetWakePrompt(latest)
		if err := runner.SendToBlock(s.Host, rexSession, blockTarget, prompt); err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		result.Woken++
	}

	return result, nil
}
