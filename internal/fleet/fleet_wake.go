package fleet

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultFleetWakeDebounce suppresses rapid burst auto-wakes for the same target session.
	DefaultFleetWakeDebounce = 30 * time.Second
	// DefaultFleetRewakeCooldown prevents re-waking the same unread sequence on every tick.
	DefaultFleetRewakeCooldown = 5 * time.Minute
)

var (
	highSignalFleetMarkers = []string{"[done]", "[escalate]", "[approval]", "[blocked]", "[dispatch]"}
	activeTurnSpinnerRunes = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷◐◓◑◒"
	activeTurnPhrases      = []string{
		"esc to interrupt", "ctrl+c to interrupt", "ctrl+c to cancel",
		"thinking...", "thinking…", "generating...", "generating…",
		"streaming...", "streaming…", "running tool", "working...", "working…",
	}
	promptMarkers = []string{">", "❯", "›"}
	fleetWakeMu   sync.Mutex
)

type fleetWakeDebounceState struct {
	LastWakeAt time.Time `json:"last_wake_at"`
	LastSeq    int64     `json:"last_seq"`
}

type fleetWakeClaimResult struct {
	Claimed, HadPrev bool
	PrevState        fleetWakeDebounceState
	Path             string
	Now              time.Time
	Seq              int64
}

// IsHighSignalFleetMessage reports whether text carries a leading high-signal Fleet Board marker.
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

// FormatFleetWakePrompt formats a concise wake-up prompt for an idle or waiting orchestrator pane.
func FormatFleetWakePrompt(msg bsq.FleetBoardMessage) string {
	from := strings.TrimSpace(msg.From)
	if from == "" {
		from = "unknown"
	}
	kind := "message"
	if IsDispatchMessage(msg.Text) {
		kind = "dispatch"
	}
	return fmt.Sprintf("New Fleet Board %s (#%d) from %s — read and action it now.", kind, msg.Seq, from)
}

func resolveFleetBoardDirWithState(boardDir, stateDir string, getenv func(string) string) (string, error) {
	if d := strings.TrimSpace(boardDir); d != "" {
		return d, nil
	}
	if s := strings.TrimSpace(stateDir); s != "" {
		return filepath.Join(s, "boards"), nil
	}
	return bsq.FleetBoardDir(getenv)
}

func fleetWakeDebouncePath(stateDir, project, session string) (string, error) {
	project, session = strings.TrimSpace(project), strings.TrimSpace(session)
	if project == "" {
		return "", errors.New("fleet wake debounce requires a non-empty project")
	}
	if err := bsq.ValidateProjectName(project); err != nil {
		return "", err
	}
	if session == "" {
		return "", errors.New("fleet wake debounce requires a non-empty session")
	}
	if strings.Contains(session, "..") || strings.ContainsAny(session, "/\\") {
		return "", fmt.Errorf("invalid session name %q for wake debounce", session)
	}
	return filepath.Join(stateDir, "wake-debounce", bsq.SanitiseSessionName(project), bsq.SanitiseSessionName(session)+".json"), nil
}

func withFleetWakeLock(path string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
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

// TryClaimFleetWake records an auto-wake attempt for (project, session) under stateDir/wake-debounce.
func TryClaimFleetWake(stateDir, project, session string, seq int64, now time.Time, window time.Duration) (bool, error) {
	res, err := tryClaimFleetWakeLocked(stateDir, project, session, seq, now, window, 0, false)
	return res.Claimed, err
}

func tryClaimFleetWakeLocked(stateDir, project, session string, seq int64, now time.Time, debounceWindow, rewakeCooldown time.Duration, bypassDebounce bool) (fleetWakeClaimResult, error) {
	if stateDir = strings.TrimSpace(stateDir); stateDir == "" {
		stateDir = bsq.StateRootDir(os.Getenv)
	}
	path, err := fleetWakeDebouncePath(stateDir, project, session)
	if err != nil {
		return fleetWakeClaimResult{}, err
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	if debounceWindow <= 0 {
		debounceWindow = DefaultFleetWakeDebounce
	}

	var res fleetWakeClaimResult
	err = withFleetWakeLock(path, func() error {
		var prev fleetWakeDebounceState
		var hadPrev bool
		if raw, readErr := os.ReadFile(path); readErr == nil {
			if json.Unmarshal(raw, &prev) == nil && !prev.LastWakeAt.IsZero() {
				hadPrev = true
				elapsed := now.Sub(prev.LastWakeAt)
				if !bypassDebounce && (elapsed < debounceWindow || (rewakeCooldown > 0 && seq > 0 && prev.LastSeq == seq && elapsed < rewakeCooldown)) {
					return nil
				}
			}
		} else if !errors.Is(readErr, fs.ErrNotExist) {
			return fmt.Errorf("read wake debounce state: %w", readErr)
		}
		if err := bsq.WriteJSONAtomic(path, fleetWakeDebounceState{LastWakeAt: now, LastSeq: seq}, 0o644); err != nil {
			return err
		}
		res = fleetWakeClaimResult{Claimed: true, HadPrev: hadPrev, PrevState: prev, Path: path, Now: now, Seq: seq}
		return nil
	})
	return res, err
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
		if json.Unmarshal(raw, &cur) != nil || cur.LastSeq != claim.Seq || !cur.LastWakeAt.Equal(claim.Now) {
			return nil
		}
		if claim.HadPrev {
			return bsq.WriteJSONAtomic(claim.Path, claim.PrevState, 0o644)
		}
		if err := os.Remove(claim.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

func isSessionStateSafeToWake(state string) bool { return state == "idle" || state == "waiting" }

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

func isOrchestratorPaneSafeToWake(paneOutput string) (bool, string) {
	if strings.TrimSpace(paneOutput) == "" {
		return false, "empty_capture"
	}
	var tail []string
	for _, line := range strings.Split(paneOutput, "\n") {
		if t := strings.TrimRight(strings.TrimSuffix(line, "\r"), " \t"); strings.TrimSpace(t) != "" {
			tail = append(tail, t)
		}
	}
	if len(tail) == 0 {
		return false, "empty_capture"
	}
	if len(tail) > 15 {
		tail = tail[len(tail)-15:]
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

	inBoxBottom, sawBoxContent := false, false
	for i := len(tail) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(tail[i])
		if strings.HasPrefix(trimmed, "╰") || strings.HasPrefix(trimmed, "└") {
			inBoxBottom, sawBoxContent = true, false
			continue
		}
		if strings.HasPrefix(trimmed, "╭") || strings.HasPrefix(trimmed, "┌") {
			inBoxBottom, sawBoxContent = false, false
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
			return strings.TrimSpace(line[len(border) : len(line)-len(border)]), true
		}
	}
	return "", false
}

func matchPromptMarker(trimmed string) (matched, empty bool) {
	for _, marker := range promptMarkers {
		if strings.HasPrefix(trimmed, marker) {
			return true, strings.TrimSpace(trimmed[len(marker):]) == ""
		}
	}
	return false, false
}

// FleetWakeSweepOptions configures SweepUnreadHighSignalWakes.
type FleetWakeSweepOptions struct {
	Project, StateDir, BoardDir    string
	LocalOnly                      bool
	Report                         *FleetReport
	Runner                         FleetRunner
	Getenv                         func(string) string
	Now                            func() time.Time
	DebounceWindow, RewakeCooldown time.Duration
}

// FleetWakeSweepResult summarises one deterministic mechanical wake sweep.
type FleetWakeSweepResult struct {
	Checked, Woken, Skipped int
	Errors                  []string
}

// SweepUnreadHighSignalWakes wakes idle or waiting sessions with unread high-signal Fleet Board messages.
func SweepUnreadHighSignalWakes(opts FleetWakeSweepOptions) (FleetWakeSweepResult, error) {
	var result FleetWakeSweepResult
	getenv := bsq.ResolveGetenv(opts.Getenv)
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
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
		stateDir = bsq.StateRootDir(getenv)
	}
	boardDir, err := resolveFleetBoardDirWithState(opts.BoardDir, opts.StateDir, getenv)
	if err != nil {
		return result, err
	}
	var report FleetReport
	if opts.Report != nil {
		report = *opts.Report
	} else {
		report = DiscoverFleet(FleetOptions{Project: opts.Project, LocalOnly: opts.LocalOnly, Runner: runner, StateDir: opts.StateDir})
	}
	if err := report.LocalError(); err != nil {
		return result, err
	}

	for _, s := range report.Sessions {
		sessionProject, workdir := strings.TrimSpace(s.Project), "."
		if s.Host == "local" && strings.TrimSpace(s.Workspace) != "" {
			workdir = strings.TrimSpace(s.Workspace)
		}
		if sessionProject == "" || (opts.Project != "" && !strings.EqualFold(sessionProject, opts.Project)) ||
			!isSessionStateSafeToWake(s.State) || !bsq.ResolveBoolConfig(nil, workdir, bsq.EnvFleetAutoWake, bsq.DefaultFleetAutoWake, getenv) {
			result.Skipped++
			continue
		}
		result.Checked++

		unread, err := bsq.ReadUnreadFleetMessagesInDir(boardDir, sessionProject, s.Session, false)
		if err != nil {
			if bsq.IsPermissionError(err) {
				return result, err
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		var latest bsq.FleetBoardMessage
		var found bool
		for _, m := range unread {
			if !strings.EqualFold(strings.TrimSpace(m.From), s.Session) && IsHighSignalFleetMessage(m.Text) {
				latest, found = m, true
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
			if bsq.IsPermissionError(err) {
				return result, err
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		if !claim.Claimed {
			result.Skipped++
			continue
		}
		if err := runner.SendToBlock(s.Host, rexSession, blockTarget, FormatFleetWakePrompt(latest)); err != nil {
			rollbackFleetWakeClaim(claim)
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		result.Woken++
	}
	return result, nil
}
