package bsq

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

var fleetWakeMu sync.Mutex

type fleetWakeClaimResult struct {
	Claimed   bool
	HadPrev   bool
	PrevState fleetWakeDebounceState
	Path      string
	Now       time.Time
	Seq       int64
}

func withFleetWakeLock(path string, fn func() error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create wake debounce directory: %w", err)
	}
	fleetWakeMu.Lock()
	defer fleetWakeMu.Unlock()

	lockFile, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("open wake debounce lock: %w", err)
	}
	defer lockFile.Close()

	if err := lockFleetWakeFile(lockFile); err != nil {
		return fmt.Errorf("lock wake debounce file: %w", err)
	}
	defer unlockFleetWakeFile(lockFile)

	return fn()
}

// TryClaimFleetWake records an auto-wake attempt for (project, session) under
// stateDir/wake-debounce and returns false if a wake was already claimed within
// window.
func TryClaimFleetWake(stateDir, project, session string, seq int64, now time.Time, window time.Duration) (bool, error) {
	return tryClaimFleetWakeWithCooldown(stateDir, project, session, seq, now, window, 0)
}

func tryClaimFleetWakeWithCooldown(stateDir, project, session string, seq int64, now time.Time, debounceWindow, rewakeCooldown time.Duration) (bool, error) {
	res, err := tryClaimFleetWakeLocked(stateDir, project, session, seq, now, debounceWindow, rewakeCooldown, false)
	return res.Claimed, err
}

func tryClaimFleetWakeLocked(stateDir, project, session string, seq int64, now time.Time, debounceWindow, rewakeCooldown time.Duration, bypassDebounce bool) (fleetWakeClaimResult, error) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		stateDir = StateRootDir(os.Getenv)
	}
	path, err := fleetWakeDebouncePath(stateDir, project, session)
	if err != nil {
		return fleetWakeClaimResult{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if debounceWindow <= 0 {
		debounceWindow = DefaultFleetWakeDebounce
	}

	var res fleetWakeClaimResult
	err = withFleetWakeLock(path, func() error {
		var prev fleetWakeDebounceState
		var hadPrev bool
		raw, readErr := os.ReadFile(path)
		if readErr == nil {
			if jsonErr := json.Unmarshal(raw, &prev); jsonErr == nil && !prev.LastWakeAt.IsZero() {
				hadPrev = true
				if !bypassDebounce {
					elapsed := now.Sub(prev.LastWakeAt)
					if elapsed < debounceWindow {
						return nil
					}
					if rewakeCooldown > 0 && seq > 0 && prev.LastSeq == seq && elapsed < rewakeCooldown {
						return nil
					}
				}
			}
		} else if !os.IsNotExist(readErr) && !errors.Is(readErr, fs.ErrNotExist) {
			return fmt.Errorf("read wake debounce state: %w", readErr)
		}

		if writeErr := writeFleetWakeDebounceState(path, fleetWakeDebounceState{
			LastWakeAt: now,
			LastSeq:    seq,
		}); writeErr != nil {
			return writeErr
		}
		res = fleetWakeClaimResult{
			Claimed:   true,
			HadPrev:   hadPrev,
			PrevState: prev,
			Path:      path,
			Now:       now,
			Seq:       seq,
		}
		return nil
	})
	if err != nil {
		return fleetWakeClaimResult{}, err
	}
	return res, nil
}

func rollbackFleetWakeClaim(claim fleetWakeClaimResult) {
	if !claim.Claimed || strings.TrimSpace(claim.Path) == "" {
		return
	}
	_ = withFleetWakeLock(claim.Path, func() error {
		raw, err := os.ReadFile(claim.Path)
		if err != nil {
			return nil
		}
		var cur fleetWakeDebounceState
		if err := json.Unmarshal(raw, &cur); err != nil {
			return nil
		}
		if cur.LastSeq != claim.Seq || !cur.LastWakeAt.Equal(claim.Now) {
			return nil
		}
		if claim.HadPrev {
			return writeFleetWakeDebounceState(claim.Path, claim.PrevState)
		}
		if err := os.Remove(claim.Path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	})
}

func isSessionStateSafeToWake(state string) bool {
	return state == "idle" || state == "waiting"
}

func isOrchestratorPromptReady(runner FleetRunner, target FleetSession, rexSession, blockTarget string) bool {
	if !isSessionStateSafeToWake(target.State) || runner == nil {
		return false
	}
	capOut, err := runner.CapturePane(target.Host, rexSession, blockTarget)
	if err != nil {
		return false
	}
	ok, _ := isOrchestratorPaneSafeToWake(capOut)
	return ok
}

var activeTurnSpinnerRunes = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷◐◓◑◒"

var activeTurnPhrases = []string{
	"esc to interrupt",
	"ctrl+c to interrupt",
	"ctrl+c to cancel",
	"thinking...",
	"thinking…",
	"generating...",
	"generating…",
	"streaming...",
	"streaming…",
	"running tool",
	"working...",
	"working…",
}

var promptMarkers = []string{">", "❯", "›"}

func isOrchestratorPaneSafeToWake(paneOutput string) (bool, string) {
	if strings.TrimSpace(paneOutput) == "" {
		return false, "empty_capture"
	}
	rawLines := strings.Split(paneOutput, "\n")
	var tail []string
	for _, line := range rawLines {
		trimmedRight := strings.TrimRight(strings.TrimSuffix(line, "\r"), " \t")
		if strings.TrimSpace(trimmedRight) == "" {
			continue
		}
		tail = append(tail, trimmedRight)
	}
	if len(tail) == 0 {
		return false, "empty_capture"
	}
	const maxTailLines = 15
	if len(tail) > maxTailLines {
		tail = tail[len(tail)-maxTailLines:]
	}

	for _, line := range tail {
		if strings.ContainsAny(line, activeTurnSpinnerRunes) {
			return false, "active_turn_spinner"
		}
		lower := strings.ToLower(line)
		for _, phrase := range activeTurnPhrases {
			if strings.Contains(lower, phrase) {
				return false, "active_turn_indicator"
			}
		}
	}

	inBoxBottom := false
	sawBoxContent := false
	for i := len(tail) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(tail[i])
		if strings.HasPrefix(trimmed, "╰") || strings.HasPrefix(trimmed, "└") {
			inBoxBottom = true
			sawBoxContent = false
			continue
		}
		if strings.HasPrefix(trimmed, "╭") || strings.HasPrefix(trimmed, "┌") {
			inBoxBottom = false
			sawBoxContent = false
			continue
		}

		if inner, ok := stripBoxBorder(trimmed); ok {
			if matched, empty := matchPromptMarker(inner); matched {
				if !empty {
					return false, "dirty_prompt"
				}
				if inBoxBottom && sawBoxContent {
					return false, "dirty_multiline_prompt"
				}
				return true, "empty_prompt"
			}
			if inBoxBottom && inner != "" {
				sawBoxContent = true
			}
			continue
		}

		if matched, empty := matchPromptMarker(trimmed); matched {
			if !empty {
				return false, "dirty_prompt"
			}
			return true, "empty_prompt"
		}
	}

	return false, "no_idle_prompt"
}

func stripBoxBorder(line string) (string, bool) {
	for _, border := range []string{"│", "┃"} {
		if strings.HasPrefix(line, border) && strings.HasSuffix(line, border) && len(line) >= 2*len(border) {
			inner := line[len(border) : len(line)-len(border)]
			return strings.TrimSpace(inner), true
		}
	}
	return "", false
}

func matchPromptMarker(trimmed string) (matched, empty bool) {
	for _, marker := range promptMarkers {
		if strings.HasPrefix(trimmed, marker) {
			rest := strings.TrimSpace(trimmed[len(marker):])
			return true, rest == ""
		}
	}
	return false, false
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
		if !isSessionStateSafeToWake(s.State) {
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

		rexSession := s.RexSession()
		blockTarget := resolveOrchestratorBlockTarget(runner, s, rexSession)
		if !isOrchestratorPromptReady(runner, s, rexSession, blockTarget) {
			result.Skipped++
			continue
		}

		claim, err := tryClaimFleetWakeLocked(stateDir, sessionProject, s.Session, latest.Seq, now, debounceWindow, rewakeCooldown, false)
		if err != nil {
			if IsPermissionError(err) {
				return result, err
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		if !claim.Claimed {
			result.Skipped++
			continue
		}

		prompt := FormatFleetWakePrompt(latest)
		if err := runner.SendToBlock(s.Host, rexSession, blockTarget, prompt); err != nil {
			rollbackFleetWakeClaim(claim)
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		result.Woken++
	}

	return result, nil
}
